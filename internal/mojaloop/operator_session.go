package mojaloop

import (
	"crypto/sha256"
	"crypto/subtle"
	"html/template"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const operatorSessionTTL = 30 * time.Minute
const operatorSessionLimit = 512

var operatorSignInTemplate = template.Must(template.ParseFS(webFiles, "web/operator-sign-in.html"))

func operatorSignInPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Browsers can send Origin: null on form posts under no-referrer.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	_ = operatorSignInTemplate.Execute(w, message)
}

func operatorSessionCookie(origin string) http.Cookie {
	cookie := http.Cookie{Name: "rasul-operator", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode}
	if strings.HasPrefix(origin, "https://") {
		cookie.Name = "__Host-rasul-operator"
		cookie.Secure = true
	}
	return cookie
}

func (d *dashboard) operatorAuthorized(user, password string) bool {
	hash := sha256.Sum256([]byte(password))
	return user == "operator" && subtle.ConstantTimeCompare(hash[:], d.password[:]) == 1
}

func (d *dashboard) browserSession(r *http.Request, origin string) bool {
	cookie, err := r.Cookie(operatorSessionCookie(origin).Name)
	if err != nil {
		return false
	}
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	return time.Now().Before(d.operatorSessions[cookie.Value])
}

func (d *dashboard) signInOperator(w http.ResponseWriter, r *http.Request, origin string) {
	if !dashboardOriginMatches(r, origin) {
		operatorSignInPage(w, http.StatusForbidden, "Open AMDTK and submit the sign-in form again.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil || !d.operatorAuthorized(r.PostForm.Get("username"), r.PostForm.Get("password")) {
		operatorSignInPage(w, http.StatusUnauthorized, "The username or password is incorrect.")
		return
	}

	now := time.Now()
	cookie := operatorSessionCookie(origin)
	cookie.Value = oauth2.GenerateVerifier()
	cookie.MaxAge = int(operatorSessionTTL.Seconds())
	d.sessionMu.Lock()
	if old, err := r.Cookie(cookie.Name); err == nil {
		delete(d.operatorSessions, old.Value)
	}
	for id, expiration := range d.operatorSessions {
		if !now.Before(expiration) {
			delete(d.operatorSessions, id)
		}
	}
	if len(d.operatorSessions) >= operatorSessionLimit {
		d.sessionMu.Unlock()
		operatorSignInPage(w, http.StatusServiceUnavailable, "AMDTK has reached its active sign-in limit. Try again later.")
		return
	}
	d.operatorSessions[cookie.Value] = now.Add(operatorSessionTTL)
	d.sessionMu.Unlock()
	http.SetCookie(w, &cookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (d *dashboard) signOutOperator(w http.ResponseWriter, r *http.Request, origin string) {
	cookie := operatorSessionCookie(origin)
	if old, err := r.Cookie(cookie.Name); err == nil {
		d.sessionMu.Lock()
		delete(d.operatorSessions, old.Value)
		d.sessionMu.Unlock()
	}
	cookie.MaxAge = -1
	http.SetCookie(w, &cookie)
	writeJSON(w, http.StatusOK, map[string]string{"redirect": "/auth/signed-out"})
}

func dashboardOriginMatches(r *http.Request, origin string) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == origin
}
