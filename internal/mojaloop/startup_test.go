package mojaloop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardRoleSelection(t *testing.T) {
	const origin = "http://127.0.0.1:9080"
	const password = "test-dashboard-password"
	for _, role := range []string{roleHub, roleDFSP} {
		t.Run(role, func(t *testing.T) {
			target := cluster{timeout: time.Second}
			d := newDashboard(context.Background(), target, password)
			d.role, d.roleFile = "", filepath.Join(t.TempDir(), "role.json")
			send := func(handler http.Handler, method, path, data string, authenticated, sameOrigin bool) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(method, origin+path, strings.NewReader(data))
				if authenticated {
					req.SetBasicAuth("operator", password)
				}
				if sameOrigin {
					req.Header.Set("Origin", origin)
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				return rec
			}
			handler := d.routes()
			page := send(handler, "GET", "/", "", true, false)
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Continue as DFSP operator") {
				t.Fatalf("startup page: %d %s", page.Code, page.Body)
			}
			if response := send(handler, "GET", "/api/setup", "", true, false); response.Code != http.StatusNotFound {
				t.Fatalf("unconfigured dashboard reached a Hub API: %d", response.Code)
			}
			payload := `{"role":"` + role + `"}`
			if response := send(handler, "POST", "/api/startup", payload, false, true); response.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated role selection: %d", response.Code)
			}
			if response := send(handler, "POST", "/api/startup", payload, true, false); response.Code != http.StatusForbidden {
				t.Fatalf("cross-origin role selection: %d", response.Code)
			}
			if response := send(handler, "POST", "/api/startup", payload, true, true); response.Code != http.StatusOK {
				t.Fatalf("role selection: %d %s", response.Code, response.Body)
			}
			saved, err := dashboardRole(d.roleFile, "", true)
			if err != nil || saved != role {
				t.Fatalf("restart role: %q %v", saved, err)
			}
			d = newDashboard(context.Background(), target, password)
			d.role, d.roleFile = saved, filepath.Join(t.TempDir(), "role.json")
			handler = d.routes()
			hub := send(handler, "GET", "/api/setup", "", true, false).Code
			dfsp := send(handler, "GET", "/api/dfsp-operator", "", true, false).Code
			if role == roleHub && (hub != 200 || dfsp != 404) || role == roleDFSP && (hub != 404 || dfsp != 200) {
				t.Fatalf("wrong routes for role %q, Hub %d, DFSP %d", role, hub, dfsp)
			}
			if role == roleDFSP {
				for _, path := range []string{"/api/setup", "/api/deployments", "/api/mcm/install", "/api/dfsp-testing/collections"} {
					if response := send(handler, "POST", path, "{}", true, true); response.Code != http.StatusNotFound {
						t.Errorf("DFSP dashboard reached Hub mutation %s: %d", path, response.Code)
					}
				}
				page = send(handler, "GET", "/", "", true, false)
				if page.Code != 200 || !strings.Contains(page.Body.String(), "DFSP adapter") {
					t.Fatalf("DFSP page: %d %s", page.Code, page.Body)
				}
			}
		})
	}
}
