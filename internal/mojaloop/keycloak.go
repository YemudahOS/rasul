package mojaloop

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	keycloakCallback      = "/auth/callback"
	keycloakLoginCookie   = "__Host-rasul-login"
	keycloakSessionCookie = "__Host-rasul-session"
	keycloakLoginTTL      = 5 * time.Minute
	keycloakSessionTTL    = 30 * time.Minute
	keycloakMaxEntries    = 512
)

type keycloakConfig struct {
	issuer, clientID, secret, role string
}

type keycloakLogin struct {
	State, Nonce, Verifier string
	Expires                time.Time
}

type keycloakAuth struct {
	oauth       oauth2.Config
	verifier    *oidc.IDTokenVerifier
	client      *http.Client
	logoutURL   string
	role        string
	loginCipher cipher.AEAD
	mu          sync.Mutex
	sessions    map[string]time.Time
}

func newKeycloak(ctx context.Context, cfg keycloakConfig, origin publicOrigin, client *http.Client) (*keycloakAuth, error) {
	if cfg == (keycloakConfig{}) {
		return nil, nil
	}
	if cfg.issuer == "" || cfg.clientID == "" || cfg.secret == "" {
		return nil, errors.New("set RASUL_KEYCLOAK_ISSUER, RASUL_KEYCLOAK_CLIENT_ID and RASUL_KEYCLOAK_CLIENT_SECRET together")
	}
	if origin.url == "" {
		return nil, errors.New("Keycloak sign-in requires -public-url for AMDTK's HTTPS address")
	}
	issuer, err := keycloakHTTPSURL(strings.TrimRight(cfg.issuer, "/"))
	if err != nil || issuer.Path == "" {
		return nil, errors.New("RASUL_KEYCLOAK_ISSUER must be an HTTPS realm URL")
	}
	// Use the same TLS and redirect rules for discovery, token exchange, and JWKS.
	transport := *client
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	providerContext := oidc.ClientContext(ctx, &transport)
	discovery, cancel := context.WithTimeout(providerContext, 10*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(discovery, issuer.String())
	if err != nil {
		return nil, errors.New("could not reach Keycloak discovery at the configured HTTPS realm URL")
	}
	var metadata struct {
		JWKS   string `json:"jwks_uri"`
		Logout string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, errors.New("invalid Keycloak discovery document")
	}
	endpoint := provider.Endpoint()
	for _, value := range []string{endpoint.AuthURL, endpoint.TokenURL, metadata.JWKS, metadata.Logout} {
		target, err := keycloakHTTPSURL(value)
		if err != nil || httpsAuthority(target.Host) != httpsAuthority(issuer.Host) {
			return nil, errors.New("Keycloak discovery must advertise HTTPS endpoints on the issuer host")
		}
	}
	if cfg.role == "" {
		cfg.role = "rasul-operator"
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	logout, _ := url.Parse(metadata.Logout)
	logout.RawQuery = url.Values{"client_id": {cfg.clientID}, "post_logout_redirect_uri": {origin.url + "/auth/signed-out"}}.Encode()
	var key [32]byte
	rand.Read(key[:])
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	loginCipher, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &keycloakAuth{
		oauth: oauth2.Config{ClientID: cfg.clientID, ClientSecret: cfg.secret, Endpoint: endpoint,
			RedirectURL: origin.url + keycloakCallback, Scopes: []string{oidc.ScopeOpenID}},
		verifier: provider.VerifierContext(providerContext, &oidc.Config{ClientID: cfg.clientID, SupportedSigningAlgs: []string{oidc.RS256}}),
		client:   &transport, logoutURL: logout.String(), role: cfg.role,
		loginCipher: loginCipher, sessions: make(map[string]time.Time),
	}, nil
}

func keycloakHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, errors.New("expected an HTTPS URL")
	}
	return u, nil
}

func setKeycloakCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (a *keycloakAuth) signIn(w http.ResponseWriter, r *http.Request) {
	login := keycloakLogin{State: oauth2.GenerateVerifier(), Nonce: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(), Expires: time.Now().Add(keycloakLoginTTL)}
	data, err := json.Marshal(login)
	if err != nil {
		keycloakPage(w, http.StatusInternalServerError, "AMDTK could not start sign-in.")
		return
	}
	sealed := base64.RawURLEncoding.EncodeToString(a.loginCipher.Seal(nil, nil, data, nil))
	setKeycloakCookie(w, keycloakLoginCookie, sealed, int(keycloakLoginTTL.Seconds()))
	http.Redirect(w, r, a.oauth.AuthCodeURL(login.State, oidc.Nonce(login.Nonce), oauth2.S256ChallengeOption(login.Verifier)), http.StatusSeeOther)
}

func (a *keycloakAuth) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cookie, err := r.Cookie(keycloakLoginCookie)
	if err != nil || len(q["state"]) != 1 {
		keycloakPage(w, http.StatusBadRequest, "Sign-in expired. Start again.")
		return
	}
	sealed, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		keycloakPage(w, http.StatusBadRequest, "Sign-in expired. Start again.")
		return
	}
	data, err := a.loginCipher.Open(nil, nil, sealed, nil)
	var login keycloakLogin
	if err != nil || json.Unmarshal(data, &login) != nil || !time.Now().Before(login.Expires) ||
		subtle.ConstantTimeCompare([]byte(login.State), []byte(q.Get("state"))) != 1 {
		keycloakPage(w, http.StatusBadRequest, "Sign-in expired. Start again.")
		return
	}
	setKeycloakCookie(w, keycloakLoginCookie, "", -1)
	if q.Get("error") != "" || len(q["code"]) != 1 || q.Get("code") == "" {
		keycloakPage(w, http.StatusUnauthorized, "Keycloak did not complete sign-in.")
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), a.client), 12*time.Second)
	defer cancel()
	token, err := a.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(login.Verifier))
	if err != nil {
		keycloakPage(w, http.StatusBadGateway, "AMDTK could not complete sign-in with Keycloak.")
		return
	}
	raw, _ := token.Extra("id_token").(string)
	identity, err := a.verifier.Verify(ctx, raw)
	var claims struct {
		Roles           []string `json:"rasul_roles"`
		AuthorizedParty string   `json:"azp"`
	}
	if err != nil || identity.Subject == "" || identity.Nonce != login.Nonce || identity.Claims(&claims) != nil ||
		(claims.AuthorizedParty != "" && claims.AuthorizedParty != a.oauth.ClientID) ||
		(len(identity.Audience) > 1 && claims.AuthorizedParty == "") {
		keycloakPage(w, http.StatusUnauthorized, "AMDTK could not verify this Keycloak sign-in.")
		return
	}
	if !slices.Contains(claims.Roles, a.role) {
		keycloakPage(w, http.StatusForbidden, "Your Keycloak account needs the AMDTK operator role.")
		return
	}
	id := oauth2.GenerateVerifier()
	now := time.Now()
	old, _ := r.Cookie(keycloakSessionCookie)
	a.mu.Lock()
	if old != nil {
		delete(a.sessions, old.Value)
	}
	for key, expires := range a.sessions {
		if !now.Before(expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= keycloakMaxEntries {
		a.mu.Unlock()
		keycloakPage(w, http.StatusServiceUnavailable, "AMDTK has reached its active sign-in limit. Try again later.")
		return
	}
	a.sessions[id] = now.Add(keycloakSessionTTL)
	a.mu.Unlock()
	setKeycloakCookie(w, keycloakSessionCookie, id, int(keycloakSessionTTL.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *keycloakAuth) authorize(w http.ResponseWriter, r *http.Request, origin, publicURL string, files http.Handler) bool {
	if origin != publicURL {
		http.Error(w, "Open AMDTK at its configured HTTPS address to sign in.", http.StatusForbidden)
		return false
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/auth/login":
			a.signIn(w, r)
			return false
		case keycloakCallback:
			a.callback(w, r)
			return false
		case "/auth/signed-out":
			keycloakPage(w, http.StatusOK, "You signed out of AMDTK.")
			return false
		case "/styles.css", "/geist.woff2":
			files.ServeHTTP(w, r)
			return false
		}
	}
	if a.hasSession(r) {
		return true
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/" || r.Header.Get("Sec-Fetch-Mode") == "navigate") &&
		!strings.HasPrefix(r.URL.Path, "/api/") {
		keycloakPage(w, http.StatusUnauthorized, "Use your operator account to open the dashboard.")
	} else {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Sign in to AMDTK again to continue."})
	}
	return false
}

func (a *keycloakAuth) hasSession(r *http.Request) bool {
	cookie, err := r.Cookie(keycloakSessionCookie)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.sessions[cookie.Value])
}

func (a *keycloakAuth) signOut(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(keycloakSessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
	}
	setKeycloakCookie(w, keycloakSessionCookie, "", -1)
	writeJSON(w, http.StatusOK, map[string]string{"redirect": a.logoutURL})
}

var keycloakPageTemplate = template.Must(template.ParseFS(webFiles, "web/sign-in.html"))

func keycloakPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_ = keycloakPageTemplate.Execute(w, message)
}
