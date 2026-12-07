package mojaloop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestOperatorBrowserLoginAndLogout(t *testing.T) {
	const password = "sandbox-operator-password"
	const address = "https://amdtk.example.com"
	d := newDashboard(context.Background(), cluster{}, password)
	d.publicOrigin, _ = parsePublicOrigin(address)
	handler := d.routes()
	send := func(method, path, origin string, form url.Values, cookie *http.Cookie, browser bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, address+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "127.0.0.1:9000"
		req.Header.Set("X-Forwarded-Proto", "https")
		// A browser might retain credentials from before the session form existed.
		req.SetBasicAuth("operator", password)
		if browser {
			req.Header.Set("Sec-Fetch-Mode", "same-origin")
			if method == http.MethodGet && path == "/" {
				req.Header.Set("Sec-Fetch-Mode", "navigate")
			}
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	page := send(http.MethodGet, "/", "", nil, nil, true)
	if page.Code != http.StatusUnauthorized || page.Header().Get("WWW-Authenticate") != "" ||
		page.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(page.Body.String(), `action="/auth/login"`) {
		t.Fatalf("expected the AMDTK sign-in form, got HTTP %d", page.Code)
	}
	form := url.Values{"username": {"operator"}, "password": {password}}
	if res := send(http.MethodPost, "/auth/login", "https://other.example.com", form, nil, true); res.Code != http.StatusForbidden {
		t.Fatalf("cross-origin login returned HTTP %d", res.Code)
	}
	if res := send(http.MethodPost, "/auth/login", address, url.Values{"username": {"operator"}, "password": {"wrong"}}, nil, true); res.Code != http.StatusUnauthorized {
		t.Fatalf("invalid operator password returned HTTP %d", res.Code)
	}
	login := send(http.MethodPost, "/auth/login", address, form, nil, true)
	cookies := login.Result().Cookies()
	if login.Code != http.StatusSeeOther || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode || !strings.HasPrefix(cookies[0].Name, "__Host-") {
		t.Fatal("login did not issue a secure browser session")
	}
	cookie := cookies[0]
	if res := send(http.MethodGet, "/auth/session", "", nil, cookie, true); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"signOut":true`) {
		t.Fatalf("session lookup returned HTTP %d", res.Code)
	}
	if res := send(http.MethodPost, "/auth/logout", "https://other.example.com", nil, cookie, true); res.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout returned HTTP %d", res.Code)
	}
	logout := send(http.MethodPost, "/auth/logout", address, nil, cookie, true)
	if cookies := logout.Result().Cookies(); logout.Code != http.StatusOK || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatal("logout did not expire the session cookie")
	}
	if res := send(http.MethodGet, "/auth/session", "", nil, cookie, true); res.Code != http.StatusUnauthorized {
		t.Fatalf("replaying the logged-out session returned HTTP %d", res.Code)
	}
	if res := send(http.MethodGet, "/auth/session", "", nil, nil, false); res.Code != http.StatusOK {
		t.Fatalf("explicit Basic credentials from an API client returned HTTP %d", res.Code)
	}
}
