package mojaloop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUninstallAdapterScopesDeletion(t *testing.T) {
	const namespace = "dfsp-examplefsp"
	const managed = `{"metadata":{"labels":{"rasul.mojaloop.io/dfsp":"examplefsp"}},"status":{"phase":"Active"}}`
	const release = `[{"name":"dfsp","chart":"mojaloop-simulator-15.2.0","status":"deployed"}]`
	const values = `{"simulators":{"examplefsp":{}}}`
	for _, tc := range []struct {
		name, namespaceJSON, releasesJSON, valuesJSON string
		wantUninstall, wantError                      bool
	}{
		{"managed adapter", managed, release, values, true, false},
		{"already absent", managed, "[]", "", false, false},
		{"absent namespace", "", "", "", false, false},
		{"external namespace", `{"metadata":{},"status":{"phase":"Active"}}`, "", "", false, true},
		{"different chart", managed, `[{"name":"dfsp","chart":"unrelated-1.0.0","status":"deployed"}]`, "", false, true},
		{"shared release", managed, release, `{"simulators":{"examplefsp":{},"otherfsp":{}}}`, false, true},
		{"pending upgrade", managed, `[{"name":"dfsp","chart":"mojaloop-simulator-15.2.0","status":"pending-upgrade"}]`, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uninstalled := false
			c := cluster{context: "sandbox", kubeconfig: "test", namespace: "mojaloop", timeout: time.Minute}
			c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				switch {
				case program == "kubectl" && strings.Contains(cmd, "get namespace "+namespace+" --ignore-not-found"):
					return []byte(tc.namespaceJSON), nil
				case program == "helm" && strings.Contains(cmd, "list --all -o json --namespace "+namespace):
					return []byte(tc.releasesJSON), nil
				case program == "helm" && strings.Contains(cmd, "get values dfsp --namespace "+namespace):
					return []byte(tc.valuesJSON), nil
				case program == "helm" && strings.Contains(cmd, "uninstall dfsp --namespace "+namespace):
					if !slices.Contains(args, "--wait") || !strings.Contains(cmd, "--timeout 1m0s") ||
						!strings.Contains(cmd, "--kube-context sandbox") {
						t.Fatalf("unexpected uninstall options: %s", cmd)
					}
					uninstalled = true
					return nil, nil
				default:
					t.Fatalf("unexpected command: %s %s", program, cmd)
					return nil, nil
				}
			}
			err := c.uninstallAdapter(context.Background(), "examplefsp", func(string) {})
			if uninstalled != tc.wantUninstall || (err != nil) != tc.wantError {
				t.Fatalf("uninstalled=%t, error=%v", uninstalled, err)
			}
		})
	}
}

func TestRemoveAdapterRejectsUnconfirmedScope(t *testing.T) {
	const password = "sandbox-operator-password"
	d := newDashboard(context.Background(), cluster{}, password)
	d.latest.State = "running"
	handler := d.routes()
	for _, tc := range []struct {
		name, origin, body string
		auth               bool
		want               int
	}{
		{"unauthenticated", "http://localhost:9080", `{"dfsp":"examplefsp"}`, false, http.StatusUnauthorized},
		{"cross origin", "https://example.com", `{"dfsp":"examplefsp"}`, true, http.StatusForbidden},
		{"reserved id", "http://localhost:9080", `{"dfsp":"hub"}`, true, http.StatusBadRequest},
		{"unexpected namespace", "http://localhost:9080", `{"dfsp":"examplefsp","namespace":"mojaloop"}`, true, http.StatusBadRequest},
		{"operation running", "http://localhost:9080", `{"dfsp":"examplefsp"}`, true, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/dfsps/remove", strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			if tc.auth {
				r.SetBasicAuth("operator", password)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, expected %d", w.Code, tc.want)
			}
		})
	}
}
