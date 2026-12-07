package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestConnectRealAdapterFromDashboard(t *testing.T) {
	const origin = "http://127.0.0.1:9080"
	const password = "test-dashboard-password"
	for _, tc := range []struct {
		name, mode, callback, backend, health string
		conflict                              bool
		state                                 string
	}{
		{"existing", "existing", "https://adapter.example.test", "", "200", false, "succeeded"},
		{"private deployment", "deploy", "", "https://wallet.example.test", "200", false, "succeeded"},
		{"unhealthy adapter", "existing", "https://adapter.example.test", "", "503", false, "failed"},
		{"preserve current callbacks", "existing", "https://adapter.example.test", "", "200", true, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cluster{namespace: "mojaloop", switchRelease: "switch", timeout: time.Second}
			var callbacks []endpoint
			var deployed, annotated bool
			if tc.conflict {
				callbacks = []endpoint{{"FSPIOP_CALLBACK_URL_QUOTES", "https://previous.example.test"}}
			}
			c.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				if program != "kubectl" {
					t.Errorf("unexpected command %s", program)
				}
				switch {
				case strings.Contains(cmd, "get configmaps -l "):
					return []byte(`{"items":[{"metadata":{"labels":{"rasul.mojaloop.io/real-dfsp":"Winaggregator"}}}]}`), nil
				case slices.Contains(args, "--raw"):
					if strings.Contains(cmd, "/endpoints") {
						if slices.Contains(args, "create") {
							var callback endpoint
							if err := json.Unmarshal(input, &callback); err != nil {
								return nil, err
							}
							callbacks = append(callbacks, callback)
						}
						return json.Marshal(callbacks)
					}
					return []byte(`{"name":"Winaggregator","isActive":1,"accounts":[{"isActive":1}]}`), nil
				case strings.Contains(cmd, "get namespace dfsp-real-winaggregator"):
					return []byte(`{"metadata":{"labels":{"rasul.mojaloop.io/dfsp":"Winaggregator"}},"status":{"phase":"Active"}}`), nil
				case strings.Contains(cmd, "get deployment scheme-adapter"):
					return nil, nil
				case strings.Contains(cmd, "get secret dfsp-jws"):
					return []byte("secret/dfsp-jws"), nil
				case strings.Contains(cmd, "apply --server-side"):
					if !strings.Contains(string(input), "rasul.mojaloop.io/backend: real") ||
						!strings.Contains(string(input), "https://wallet.example.test") ||
						!strings.Contains(string(input), "backend-https") ||
						strings.Contains(string(input), "kind: Ingress") {
						t.Error("unexpected real adapter resources")
					}
					deployed = true
					return nil, nil
				case strings.Contains(cmd, "rollout status"):
					return nil, nil
				case slices.Contains(args, "exec"):
					if strings.Contains(string(input), `"tcp":true`) {
						return []byte("connected"), nil
					}
					return []byte(tc.health), nil
				case strings.Contains(cmd, "annotate configmap rasul-real-dfsp-winaggregator"):
					annotated = true
					return nil, nil
				default:
					t.Errorf("unexpected command %s", cmd)
					return nil, nil
				}
			}
			d := newDashboard(context.Background(), c, password)
			r := httptest.NewRequest(http.MethodPost, origin+"/api/dfsps/real-adapter", strings.NewReader(
				`{"dfsp":"Winaggregator","mode":"`+tc.mode+`","callbackURL":"`+tc.callback+`","backendURL":"`+tc.backend+
					`","healthPath":"/health","confirmed":true}`))
			r.SetBasicAuth("operator", password)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			d.routes().ServeHTTP(w, r)
			if w.Code != http.StatusAccepted {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body)
			}
			var job operation
			for until := time.Now().Add(time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) {
				d.mu.Lock()
				job = d.latest
				d.mu.Unlock()
				if job.State != "running" {
					break
				}
			}
			if job.State != tc.state {
				t.Fatalf("unexpected operation: %+v", job)
			}
			if tc.state == "succeeded" {
				base := tc.callback
				if tc.mode == "deploy" {
					base = "http://scheme-adapter.dfsp-real-winaggregator.svc.cluster.local:4000"
				}
				if len(callbacks) != len(sandboxCallbacks) || !annotated || deployed != (tc.mode == "deploy") {
					t.Fatalf("unexpected deployment and callback registration: %v", callbacks)
				}
				for i, callback := range callbacks {
					if callback.Type != sandboxCallbacks[i].Type || callback.Value != base+sandboxCallbacks[i].Value {
						t.Errorf("unexpected callback %+v", callback)
					}
				}
			} else if annotated || deployed || len(callbacks) > 1 {
				t.Fatal("a failed connection wrote a new route")
			}
		})
	}
}
