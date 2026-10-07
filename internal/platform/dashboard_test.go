package platform

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardPersistentPasswordFile(t *testing.T) {
	t.Setenv("RASUL_ROOT_PASSWORD", "")
	path := filepath.Join(t.TempDir(), "root-password.txt")
	t.Setenv("RASUL_ROOT_PASSWORD_FILE", path)
	first, err := NewDashboard()
	if err != nil {
		t.Fatal(err)
	}
	password, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(password))) < 32 {
		t.Fatal("missing generated password")
	}
	second, err := NewDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if first.PasswordHash != second.PasswordHash {
		t.Fatal("password changed on restart")
	}
}

func dashboardAPI(t *testing.T) *API {
	t.Helper()
	return &API{Dashboard: &Dashboard{PasswordHash: sha256.Sum256([]byte(strings.Repeat("z", 48))), sessions: map[string]time.Time{}}, Config: testConfig(), Store: &Store{Config: testConfig(), routes: Routes{}}, Token: "api-token"}
}
func TestDashboardSession(t *testing.T) {
	a := dashboardAPI(t)
	h := a.Handler()
	login := httptest.NewRequest("POST", "http://localhost/api/v1/login", strings.NewReader(`{"username":"root","password":"`+strings.Repeat("z", 48)+`"}`))
	login.Header.Set("Origin", "http://localhost")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure cookie")
	}
	req := httptest.NewRequest("GET", "http://localhost/api/v1/dashboard", nil)
	req.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	cross := httptest.NewRequest("PUT", "http://localhost/api/v1/routes/demo", strings.NewReader(`{"v1.0.0":100}`))
	cross.AddCookie(cookies[0])
	cross.Header.Set("Origin", "https://attacker.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, cross)
	if w.Code != 401 {
		t.Fatal("cross-origin write allowed", w.Code)
	}
	logout := httptest.NewRequest("POST", "http://localhost/api/v1/logout", nil)
	logout.Header.Set("Origin", "http://localhost")
	logout.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, logout)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("logout did not revoke cookie")
	}
}
func TestDashboardLoginLimits(t *testing.T) {
	a := dashboardAPI(t)
	for i := 0; i < 11; i++ {
		r := httptest.NewRequest("POST", "http://localhost/api/v1/login", strings.NewReader(`{"username":"root","password":"bad"}`))
		r.Header.Set("Origin", "http://localhost")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		want := 401
		if i == 10 {
			want = 429
		}
		if w.Code != want {
			t.Fatal(w.Code, want)
		}
	}
}
