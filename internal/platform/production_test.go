package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type functionRunner func(context.Context, ...string) ([]byte, error)

func (f functionRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	return f(ctx, args...)
}
func TestSharedRepositoryConfigAndPush(t *testing.T) {
	c := testConfig()
	c.Manager = "deploy@manager.example.com"
	c.Identity = "key"
	c.KnownHosts = "known_hosts"
	second := c.Apps[0]
	second.Name = "mtn"
	second.Host = "mtn.example.com"
	c.Apps = append(c.Apps, second)
	file := filepath.Join(t.TempDir(), "config.json")
	b, _ := json.Marshal(c)
	if e := os.WriteFile(file, b, 0600); e != nil {
		t.Fatal(e)
	}
	loaded, e := LoadConfig(file)
	if e != nil {
		t.Fatal("shared repository rejected", e)
	}
	if ServiceName(loaded.Apps[0], "v1.0.0") == ServiceName(loaded.Apps[1], "v1.0.0") {
		t.Fatal("service names overlap")
	}
	f := &fakeRunner{}
	store, err := OpenStore(filepath.Join(t.TempDir(), "state.json"), loaded)
	if err != nil {
		t.Fatal(err)
	}
	a := &API{Config: loaded, Swarm: Swarm{f, loaded}, Store: store, WebhookToken: "webhook-token"}
	r := httptest.NewRequest("POST", "/api/v1/docker-webhook", strings.NewReader(`{"repository":{"repo_name":"org/demo"},"push_data":{"tag":"v1.0.0"}}`))
	r.Header.Set("Authorization", "Bearer webhook-token")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, app := range loaded.Apps {
		found := false
		for _, call := range f.calls {
			if slices.Equal(call, []string{"docker", "service", "inspect", ServiceName(app, "v1.0.0")}) {
				found = true
			}
		}
		if !found {
			t.Fatalf("push did not deploy %s", app.Name)
		}
	}
	c.Apps[1].Tags = []string{"v2.0.0"}
	if targets := c.PushTargets("org/demo", "v1.0.0"); len(targets) != 1 || targets[0].Name != "demo" {
		t.Fatal("tag allowlists not applied per app")
	}
}
func TestPinnedWorkerDeployment(t *testing.T) {
	for _, tc := range []struct {
		name, state, existingNode string
		existing                  bool
		wantError                 bool
	}{{"new-worker-service", "ready", "orange-worker", false, false}, {"unavailable-worker", "down", "orange-worker", false, true}, {"existing-wrong-placement", "ready", "mtn-worker", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig()
			app := c.Apps[0]
			app.NodeHostname = "orange-worker"
			var calls [][]string
			runner := functionRunner(func(ctx context.Context, args ...string) ([]byte, error) {
				calls = append(calls, args)
				cmd := strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "node inspect"):
					return []byte(`[{"Spec":{"Role":"worker","Availability":"active"},"Description":{"Hostname":"orange-worker"},"Status":{"State":"` + tc.state + `"}}]`), nil
				case strings.Contains(cmd, "network ls"):
					return []byte(c.Network), nil
				case strings.Contains(cmd, "network inspect"):
					return []byte(`[{"Driver":"overlay","Scope":"swarm","Labels":{"rasul.managed":"true"},"Options":{"encrypted":""}}]`), nil
				case strings.Contains(cmd, "service ps"):
					return []byte(`{"DesiredState":"Running","CurrentState":"Running 1 second ago"}`), nil
				case strings.Contains(cmd, "service ls"):
					if tc.existing {
						return []byte(ServiceName(app, "v1.0.0")), nil
					}
					return nil, nil
				case strings.Contains(cmd, "service create"):
					return []byte("created"), nil
				default:
					return []byte(`[{"Spec":{"Mode":{"Replicated":{"Replicas":1}},"Labels":{"rasul.managed":"true","rasul.version":"v1.0.0"},"TaskTemplate":{"ContainerSpec":{"Image":"org/demo:v1.0.0@sha256:abc"},"Placement":{"Constraints":["node.role==worker","node.hostname==` + tc.existingNode + `"]}}},"ServiceStatus":{"DesiredTasks":1,"RunningTasks":1}}]`), nil
				}
			})
			err := (Swarm{runner, c}).Deploy(context.Background(), app, "v1.0.0")
			if (err != nil) != tc.wantError {
				t.Fatal("unexpected deployment result", err)
			}
			created := false
			for _, call := range calls {
				if slices.Contains(call, "create") {
					created = true
					if tc.wantError {
						t.Fatal("invalid target mutated Swarm")
					}
					if !slices.Contains(call, "node.role==worker") || !slices.Contains(call, "node.hostname==orange-worker") {
						t.Fatal("worker constraints omitted")
					}
				}
				if slices.Contains(call, "update") {
					t.Fatal("immutable service updated")
				}
			}
			if !tc.wantError && !created {
				t.Fatal("new service not created")
			}
		})
	}
}
