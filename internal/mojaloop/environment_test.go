package mojaloop

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvironmentReusesExistingHubAndSavesBrowserSettings(t *testing.T) {
	const base = "https://toolkit.example.com"
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		switch {
		case program == "helm" && strings.Contains(command, "list --all -o json --namespace mojaloop"):
			return []byte(`[{"name":"switch","namespace":"mojaloop","chart":"mojaloop-16.0.0","status":"deployed"},{"name":"rasul-finance","namespace":"mojaloop","chart":"finance-portal-5.1.4","status":"deployed"}]`), nil
		case program == "kubectl" && strings.Contains(command, "get deployment switch-ml-testing-toolkit-frontend"):
			return []byte(`{"spec":{"template":{"metadata":{"annotations":{"rasul.mojaloop.io/toolkit-api-url":"https://toolkit.example.com@4"}}}}}`), nil
		case program == "kubectl" && strings.Contains(command, "get configmap switch-ml-testing-toolkit-frontend-config"):
			return []byte(`{"metadata":{"resourceVersion":"4"},"data":{"API_BASE_URL":"https://toolkit.example.com"}}`), nil
		case program == "kubectl" && strings.Contains(command, "rollout status deployment/switch-ml-testing-toolkit-frontend"):
			return nil, nil
		case program == "kubectl" && strings.Contains(command, "get service"):
			return []byte("service/switch-ml-testing-toolkit-frontend\nservice/switch-ml-testing-toolkit-backend\n"), nil
		case program == "kubectl" && strings.Contains(command, "get ingress switch-toolkit-browser"):
			return nil, nil
		case program == "kubectl" && strings.Contains(command, "create -f -"):
			for _, value := range []string{`"host":"toolkit.example.com"`, `"path":"/api"`, `"path":"/socket.io"`, `"path":"/"`} {
				if !strings.Contains(string(input), value) {
					t.Fatalf("missing %s in ingress: %s", value, input)
				}
			}
			return nil, nil
		default:
			t.Fatalf("unexpected command: %s %v", program, args)
			return nil, nil
		}
	}
	d := newDashboard(context.Background(), target, "sandbox-operator-password")
	d.environmentFile = filepath.Join(t.TempDir(), "settings", "environment.json")
	settings := environmentSettings{ToolkitURL: base, MCMURL: "https://mcm.example.com"}
	target.toolkitURL = base
	for _, stage := range d.hubStages(context.Background(), target, environmentRequest{environmentSettings: settings}, func(string) {}) {
		if stage.name != "Shared browser access" {
			if err := stage.run(); err != nil {
				t.Fatal(err)
			}
		}
	}
	saved, err := readEnvironment(d.environmentFile)
	if err != nil || saved != settings || d.configuredCluster().toolkitURL != base {
		t.Fatalf("persisted settings: %+v, %v", saved, err)
	}
}

func TestHubDeploymentPersistsFailureAndResumesWithoutSecrets(t *testing.T) {
	unavailable := true
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
		if unavailable {
			return []byte(`[]`), nil
		}
		return []byte(`[{"name":"switch","namespace":"mojaloop","chart":"mojaloop-16.0.0","status":"deployed"},{"name":"rasul-finance","namespace":"mojaloop","chart":"finance-portal-5.1.4","status":"deployed"}]`), nil
	}
	d := newDashboard(context.Background(), target, "sandbox-operator-password")
	d.environmentFile = filepath.Join(t.TempDir(), "environment.json")
	req := environmentRequest{VaultToken: "vault-secret", MCMDBPassword: "database-secret", MCMValues: "secret Helm values"}
	if err := d.deployHub(context.Background(), req, func(string) {}); err == nil {
		t.Fatal("expected the missing Hub to prevent deployment")
	}
	plan, err := d.readHubDeployment()
	if err != nil || len(plan.Stages) != 3 || plan.Stages[0].State != "failed" || plan.Stages[1].State != "pending" {
		t.Fatalf("incorrect failure checkpoint: %+v, %v", plan, err)
	}
	raw, err := os.ReadFile(d.environmentFile + ".deployment")
	if err != nil || strings.Contains(string(raw), "secret") {
		t.Fatalf("the saved plan included runtime credentials: %v", err)
	}
	unavailable = false
	if err := d.deployHub(context.Background(), req, func(string) {}); err != nil {
		t.Fatal(err)
	}
	plan, err = d.readHubDeployment()
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range plan.Stages {
		if stage.State != "complete" {
			t.Fatalf("retry did not complete %+v", stage)
		}
	}
}

func TestEnvironmentRequiresConfirmationForMCMRoute(t *testing.T) {
	const password = "sandbox-operator-password"
	d := newDashboard(context.Background(), cluster{}, password)
	d.environmentFile = filepath.Join(t.TempDir(), "environment.json")
	r := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/environment-setup",
		strings.NewReader(`{"mcmURL":"https://mcm.example.com","mcmRoute":true}`))
	r.Header.Set("Origin", "http://localhost:9080")
	r.SetBasicAuth("operator", password)
	w := httptest.NewRecorder()
	d.routes().ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed route returned %d: %s", w.Code, w.Body)
	}
}

func TestMCMRoutesReplaceOnlyUIAndAPIPrefixes(t *testing.T) {
	current := []json.RawMessage{
		json.RawMessage(`{"path":"/api/","pathType":"ImplementationSpecific"}`),
		json.RawMessage(`{"path":"/","pathType":"Prefix"}`),
		json.RawMessage(`{"path":"/custom","pathType":"Exact"}`),
	}
	got, err := mergeMCMPaths(current, mcmPaths())
	if err != nil || len(got) != 3 {
		t.Fatalf("expected the custom path and two standard paths: %v, %v", got, err)
	}
	for _, tc := range []struct {
		status int
		kind   string
		body   string
		want   bool
	}{
		{200, "text/html", "<html>", false},
		{200, "application/json", `{"message":"wrong shape"}`, false},
		{200, "application/json; charset=utf-8", "[]", true},
		{401, "application/json", `{"message":"unauthorized"}`, true},
	} {
		resp := &http.Response{
			StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.kind}},
			Body: io.NopCloser(strings.NewReader(tc.body)),
		}
		if mcmAPIResponse(resp) != tc.want {
			t.Errorf("unexpected API response result for %d %s %s", tc.status, tc.kind, tc.body)
		}
	}
}
