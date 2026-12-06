package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardMojaloopInstallGuards(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(profile, []byte(`{"context":"sandbox","namespace":"mojaloop","backendValues":"backend.yaml","coreValues":"core.yaml"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RASUL_MOJALOOP_PROFILE", profile)
	a := &API{Dashboard: &Dashboard{sessions: map[string]time.Time{"session": time.Now().Add(time.Minute)}}}
	post := func(origin, body string) int {
		request := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/mojaloop/deploy", strings.NewReader(body))
		request.AddCookie(&http.Cookie{Name: "rasul_session", Value: "session"})
		request.Header.Set("Origin", origin)
		response := httptest.NewRecorder()
		a.Handler().ServeHTTP(response, request)
		return response.Code
	}
	const valid = `{"context":"sandbox","namespace":"new-sandbox"}`
	const origin = "http://localhost"
	if got := post("http://different.example", valid); got != http.StatusUnauthorized {
		t.Fatalf("cross-origin install returned %d", got)
	}
	if got := post(origin, valid); got != http.StatusForbidden {
		t.Fatalf("disabled install returned %d", got)
	}
	a.mojaloopDeploy.context = context.Background()
	if got := post(origin, `{"context":"other","namespace":"new-sandbox"}`); got != http.StatusBadRequest {
		t.Fatalf("unconfirmed context returned %d", got)
	}
	if got := post(origin, `{"context":"sandbox","namespace":"../staging"}`); got != http.StatusBadRequest {
		t.Fatalf("invalid namespace returned %d", got)
	}
	a.mojaloopDeploy.run.Status = "running"
	if got := post(origin, valid); got != http.StatusConflict {
		t.Fatalf("concurrent install returned %d", got)
	}
}
