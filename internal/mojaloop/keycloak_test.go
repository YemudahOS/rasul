package mojaloop

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

func TestDashboardKeycloakAuthorization(t *testing.T) {
	const clientID = "rasul-test"
	const secret = "test-client-secret"
	const password = "test-dashboard-password"
	const browser = "https://rasul.example.test"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
	if err != nil {
		t.Fatal(err)
	}
	var codes sync.Map
	type code struct{ token, challenge string }
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host + "/realms/test"
		switch r.URL.Path {
		case "/realms/test/.well-known/openid-configuration":
			writeJSON(w, http.StatusOK, map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token",
				"jwks_uri": issuer + "/keys", "end_session_endpoint": issuer + "/logout", "id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/realms/test/keys":
			writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test", Algorithm: "RS256"}}})
		case "/realms/test/token":
			id, pass, ok := r.BasicAuth()
			item, found := codes.LoadAndDelete(r.FormValue("code"))
			if !ok || id != clientID || pass != secret || !found || r.FormValue("redirect_uri") != browser+keycloakCallback ||
				oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != item.(code).challenge {
				http.Error(w, "invalid exchange", http.StatusBadRequest)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"access_token": "test-access", "token_type": "Bearer", "id_token": item.(code).token})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	d := newDashboard(t.Context(), cluster{}, password)
	d.publicOrigin, _ = parsePublicOrigin(browser)
	issuer := provider.URL + "/realms/test"
	d.keycloak, err = newKeycloak(t.Context(), keycloakConfig{issuer: issuer, clientID: clientID, secret: secret}, d.publicOrigin, provider.Client())
	if err != nil {
		t.Fatal(err)
	}
	handler := d.routes()

	request := func(method, path, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, browser+path, nil)
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("X-Forwarded-Proto", "https")
		r.SetBasicAuth("operator", password)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/", "", nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Continue with Keycloak") || w.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("expected Keycloak sign-in page, got %d %s", w.Code, w.Body)
	}
	if w := request("GET", "/auth/session", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("password bypass returned %d", w.Code)
	}

	for _, tc := range []struct {
		name, role, tokenRole, audience string
		wrongState, wrongNonce          bool
		status                          int
	}{
		{name: "hub operator", role: roleHub, tokenRole: "rasul-operator", audience: clientID, status: http.StatusSeeOther},
		{name: "DFSP operator", role: roleDFSP, tokenRole: "rasul-operator", audience: clientID, status: http.StatusSeeOther},
		{name: "missing role", role: roleHub, tokenRole: "another-role", audience: clientID, status: http.StatusForbidden},
		{name: "wrong audience", role: roleHub, tokenRole: "rasul-operator", audience: "another-client", status: http.StatusUnauthorized},
		{name: "wrong nonce", role: roleHub, tokenRole: "rasul-operator", audience: clientID, wrongNonce: true, status: http.StatusUnauthorized},
		{name: "wrong state", role: roleHub, tokenRole: "rasul-operator", audience: clientID, wrongState: true, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.role = tc.role
			start := request("GET", "/auth/login", "", nil)
			resp := start.Result()
			defer resp.Body.Close()
			location, err := resp.Location()
			if err != nil || start.Code != http.StatusSeeOther || len(resp.Cookies()) != 1 {
				t.Fatalf("start sign-in returned %d: %v", start.Code, err)
			}
			login := resp.Cookies()[0]
			params := location.Query()
			if !login.Secure || !login.HttpOnly || login.SameSite != http.SameSiteLaxMode || login.Name != keycloakLoginCookie ||
				params.Get("redirect_uri") != browser+keycloakCallback || params.Get("code_challenge_method") != "S256" {
				t.Fatal("missing sign-in cookie attributes or PKCE settings")
			}
			state, nonce := params.Get("state"), params.Get("nonce")
			if tc.wrongState {
				state = "unexpected"
			}
			if tc.wrongNonce {
				nonce = "unexpected"
			}
			token, err := jwt.Signed(signer).Claims(map[string]any{
				"iss": issuer, "sub": "user-id", "aud": tc.audience, "exp": time.Now().Add(time.Minute).Unix(),
				"iat": time.Now().Unix(), "nonce": nonce, "rasul_roles": []string{tc.tokenRole},
			}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			codes.Store(tc.name, code{token, params.Get("code_challenge")})
			callback := request("GET", keycloakCallback+"?"+url.Values{"code": {tc.name}, "state": {state}}.Encode(), "", login)
			if callback.Code != tc.status {
				t.Fatalf("callback returned %d, want %d: %s", callback.Code, tc.status, callback.Body)
			}
			if tc.status != http.StatusSeeOther {
				return
			}
			authResponse := callback.Result()
			defer authResponse.Body.Close()
			var session *http.Cookie
			for _, cookie := range authResponse.Cookies() {
				if cookie.Name == keycloakSessionCookie {
					session = cookie
				}
			}
			if session == nil || !session.Secure || !session.HttpOnly || session.Domain != "" || session.Path != "/" {
				t.Fatal("missing secure session cookie")
			}
			if w := request("GET", "/", "", session); w.Code != http.StatusOK {
				t.Fatalf("dashboard returned %d", w.Code)
			}
			if w := request("POST", "/auth/logout", "https://elsewhere.example.test", session); w.Code != http.StatusForbidden {
				t.Fatalf("cross-origin sign-out returned %d", w.Code)
			}
			if w := request("POST", "/auth/logout", browser, session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), issuer+"/logout?") {
				t.Fatalf("sign-out returned %d: %s", w.Code, w.Body)
			}
			if w := request("GET", "/auth/session", "", session); w.Code != http.StatusUnauthorized {
				t.Fatalf("revoked session returned %d", w.Code)
			}
		})
	}
}
