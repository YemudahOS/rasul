package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDeploySimulatorUsesDedicatedNamespace(t *testing.T) {
	var usedKey, installed bool
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, nil, 0600); err != nil {
		t.Fatal(err)
	}
	c := cluster{kubeconfig: kubeconfig, context: "sandbox", namespace: "mojaloop", switchRelease: "switch", timeout: time.Minute}
	c.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		switch {
		case strings.Contains(cmd, "list --all -o json --namespace mojaloop"):
			return []byte(`[{"name":"switch","chart":"mojaloop-16.0.0","status":"deployed"}]`), nil
		case strings.Contains(cmd, "get namespace examplefsp"):
			t.Fatal("DFSP namespace missing prefix")
		case strings.Contains(cmd, "get namespace dfsp-examplefsp"), strings.Contains(cmd, "get secret dfsp-jws"):
			return nil, nil
		case strings.Contains(cmd, "get configmap rasul-real-dfsp-examplefsp"):
			return nil, nil
		case strings.Contains(cmd, "list --all -o json --namespace dfsp-examplefsp"):
			return []byte("[]"), nil
		case strings.Contains(cmd, "create -f -"):
			if strings.Contains(string(input), "kind: Secret") {
				usedKey = true
				if !strings.Contains(cmd, "--namespace dfsp-examplefsp") || !strings.Contains(string(input), "name: dfsp-jws") {
					t.Fatalf("unexpected signing secret destination: %s", cmd)
				}
			} else if !strings.Contains(string(input), "rasul.mojaloop.io/dfsp: \"examplefsp\"") {
				t.Fatal("unmarked namespace")
			}
		case strings.Contains(cmd, "apply -f -"):
			if !strings.Contains(string(input), "kubernetes.io/metadata.name: \"mojaloop\"") {
				t.Fatal("missing network policy for the Hub")
			}
		case program == "helm" && args[0] == "install":
			installed = true
			if !strings.Contains(cmd, "--namespace dfsp-examplefsp") || !strings.Contains(cmd, "--version 15.2.0") {
				t.Fatalf("unexpected Helm install: %s", cmd)
			}
			for i, arg := range args {
				if arg == "--values" {
					values, err := os.ReadFile(args[i+1])
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(values), "\"examplefsp\": {}") ||
						!strings.Contains(string(values), "switch-ml-api-adapter-service.mojaloop.svc.cluster.local") {
						t.Fatalf("unexpected simulator values: %s", values)
					}
				}
			}
		default:
			t.Fatalf("unexpected command: %s %s", program, cmd)
		}
		return nil, nil
	}
	if err := c.setup(context.Background(), deploymentRequest{Component: "simulator", DFSP: "examplefsp"}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if !usedKey || !installed {
		t.Fatal("missing DFSP signing key creation or Helm installation")
	}
}

func TestCallbackRetryPreservesExistingEndpoints(t *testing.T) {
	var saved []endpoint
	c := cluster{namespace: "mojaloop", switchRelease: "switch"}
	c.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		if program != "kubectl" || !strings.Contains(cmd, "services/http:switch-centralledger-service:80/proxy/participants/examplefsp") {
			t.Fatalf("unexpected callback request: %s %s", program, cmd)
		}
		if strings.Contains(cmd, "create --raw ") {
			var callback endpoint
			if err := json.Unmarshal(input, &callback); err != nil {
				t.Fatal(err)
			}
			saved = append(saved, callback)
			return nil, nil
		}
		if strings.HasSuffix(cmd, "/endpoints") {
			return json.Marshal(saved)
		}
		return []byte(`{"name":"examplefsp","isActive":1,"accounts":[{"isActive":1}]}`), nil
	}
	for range 2 {
		if err := c.connectCallbacks(context.Background(), "examplefsp", "dfsp-examplefsp"); err != nil {
			t.Fatal(err)
		}
	}
	if len(saved) != len(sandboxCallbacks) {
		t.Fatalf("registered %d callbacks after retry", len(saved))
	}
	saved[0].Value = "https://an-existing-adapter.example/"
	snapshot := append([]endpoint(nil), saved...)
	if err := c.connectCallbacks(context.Background(), "examplefsp", "dfsp-examplefsp"); err == nil {
		t.Fatal("an existing callback was not protected")
	}
	if !reflect.DeepEqual(saved, snapshot) {
		t.Fatal("a conflict changed callback state")
	}
}

func TestDashboardRejectsUnauthorizedAndInvalidDeployments(t *testing.T) {
	const password = "sandbox-operator-password"
	d := newDashboard(context.Background(), cluster{}, password).routes()
	for _, tc := range []struct {
		name, origin, body string
		auth               bool
		want               int
	}{
		{"needs password", "http://localhost:9080", "{}", false, http.StatusUnauthorized},
		{"same origin only", "http://example.com", "{}", true, http.StatusForbidden},
		{"valid DFSP ID", "http://localhost:9080", `{"component":"simulator","dfsp":"invalid-id"}`, true, http.StatusBadRequest},
		{"only known fields", "http://localhost:9080", `{"component":"core","valuesPath":"external.yaml"}`, true, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/deployments", strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			if tc.auth {
				r.SetBasicAuth("operator", password)
			}
			w := httptest.NewRecorder()
			d.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}
