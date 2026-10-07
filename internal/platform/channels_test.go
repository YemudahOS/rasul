package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func channelConfig() Config {
	c := testConfig()
	c.Apps[0].Tags = []string{"stable", "latest", "testing"}
	c.Apps[0].TrafficPolicy = "stable-first"
	c.Apps[0].DefaultWeights = map[string]int{"stable": 80, "latest": 15, "testing": 5}
	return c
}
func TestStableFirstPolicy(t *testing.T) {
	c := channelConfig()
	for _, weights := range []map[string]int{{"stable": 80, "latest": 15, "testing": 5}, {"stable": 100, "latest": 0, "testing": 0}, {"stable": 90, "latest": 10, "testing": 0}} {
		if e := Validate(c, Routes{"demo": weights}); e != nil {
			t.Fatal(e)
		}
	}
	for _, weights := range []map[string]int{{"stable": 40, "latest": 50, "testing": 10}, {"stable": 80, "latest": 5, "testing": 15}, {"stable": 50, "latest": 50, "testing": 0}, {"stable": 90, "latest": 0, "testing": 10}} {
		if Validate(c, Routes{"demo": weights}) == nil {
			t.Fatal("invalid channel order accepted", weights)
		}
	}
}
func TestMutableChannelsKeepOldContainersAndRoutes(t *testing.T) {
	c := channelConfig()
	app := c.Apps[0]
	digest := "sha256:" + strings.Repeat("a", 64)
	created := map[string]string{}
	pulls := 0
	runner := functionRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		switch {
		case strings.Contains(cmd, "docker pull"):
			pulls++
			return nil, nil
		case strings.Contains(cmd, "image inspect"):
			return json.Marshal([]string{app.Repository + "@" + digest})
		case strings.Contains(cmd, "network ls"):
			return []byte(c.Network), nil
		case strings.Contains(cmd, "network inspect"):
			return []byte(`[{"Driver":"overlay","Scope":"swarm","Labels":{"rasul.managed":"true"},"Options":{"encrypted":""}}]`), nil
		case strings.Contains(cmd, "service ps"):
			return []byte(`{"DesiredState":"Running","CurrentState":"Running 1 second ago"}`), nil
		case strings.Contains(cmd, "service ls"):
			for n := range created {
				if strings.Contains(cmd, "name="+n+" ") {
					return []byte(n), nil
				}
			}
			return nil, nil
		case strings.Contains(cmd, "service create"):
			for i, arg := range args {
				if arg == "--name" {
					created[args[i+1]] = strings.Split(args[len(args)-1], "@")[1]
				}
			}
			return nil, nil
		case strings.Contains(cmd, "service inspect"):
			d := created[args[len(args)-1]]
			return []byte(`[{"Spec":{"Mode":{"Replicated":{"Replicas":1}},"Labels":{"rasul.managed":"true","rasul.version":"stable","rasul.digest":"` + d + `"},"TaskTemplate":{"ContainerSpec":{"Image":"` + app.Repository + `@` + d + `"}}},"ServiceStatus":{"DesiredTasks":1,"RunningTasks":1}}]`), nil
		default:
			t.Fatal("unexpected command", args)
			return nil, nil
		}
	})
	swarm := Swarm{runner, c}
	store, e := OpenStore(filepath.Join(t.TempDir(), "state.json"), c)
	if e != nil {
		t.Fatal(e)
	}
	first, e := swarm.DeployRevision(context.Background(), app, "stable")
	if e != nil {
		t.Fatal(e)
	}
	if e = store.Record(app.Name, "stable", first); e != nil {
		t.Fatal(e)
	}
	if e = store.Set(app.Name, map[string]int{"stable": 100}); e != nil {
		t.Fatal(e)
	}
	duplicate, e := swarm.DeployRevision(context.Background(), app, "stable")
	if e != nil || duplicate != first || len(created) != 1 {
		t.Fatal("duplicate created another service", e)
	}
	digest = "sha256:" + strings.Repeat("b", 64)
	second, e := swarm.DeployRevision(context.Background(), app, "stable")
	if e != nil {
		t.Fatal(e)
	}
	if second.Service == first.Service || len(created) != 2 {
		t.Fatal("channel push overwrote running release")
	}
	if e = store.Record(app.Name, "stable", second); e != nil {
		t.Fatal(e)
	}
	if store.Routing().Targets[app.Name]["stable"] != first {
		t.Fatal("deployment moved traffic")
	}
	restarted, e := OpenStore(store.Path, c)
	if e != nil || restarted.Routing().Targets[app.Name]["stable"] != first {
		t.Fatal("restart lost selected revision", e)
	}
	latest, history := restarted.Releases()
	if latest[app.Name]["stable"] != second || len(history[app.Name]["stable"]) != 2 {
		t.Fatal("release inventory not persisted")
	}
	router := NewRouter(c)
	if e = router.UpdateSnapshot(restarted.Routing()); e != nil {
		t.Fatal(e)
	}
	requested := ""
	router.transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		requested = r.URL.Hostname()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://demo.example.com", nil))
	if requested != first.Service {
		t.Fatal("proxy followed newest channel instead of selected release")
	}
	if e = restarted.Set(app.Name, map[string]int{"stable": 100}); e != nil {
		t.Fatal(e)
	}
	if restarted.Routing().Targets[app.Name]["stable"] != second {
		t.Fatal("explicit promotion failed")
	}
	old, e := restarted.Revision(app.Name, "stable", first.Service)
	if e != nil {
		t.Fatal(e)
	}
	if e = restarted.SetTargets(app.Name, map[string]int{"stable": 100}, map[string]Release{"stable": old}); e != nil {
		t.Fatal(e)
	}
	if restarted.Routing().Targets[app.Name]["stable"] != first {
		t.Fatal("rollback failed")
	}
	if pulls != 3 {
		t.Fatal("channel resolution missing")
	}
}
func TestSnapshotRejectsUntrustedTargets(t *testing.T) {
	c := channelConfig()
	r := NewRouter(c)
	if r.UpdateSnapshot(RoutingSnapshot{Routes: Routes{"demo": {"stable": 100}}, Targets: Releases{"demo": {"stable": {Service: "external.example.com", Digest: "sha256:" + strings.Repeat("a", 64)}}}}) == nil {
		t.Fatal("accepted arbitrary upstream")
	}
	if r.Update(Routes{"demo": {"stable": 100}}) == nil {
		t.Fatal("accepted unresolved channel")
	}
}

func TestTrafficChangesDoNotWaitForDeployment(t *testing.T) {
	c := testConfig()
	store, e := OpenStore(filepath.Join(t.TempDir(), "state.json"), c)
	if e != nil {
		t.Fatal(e)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	deploymentDone := make(chan struct{})
	defer func() { close(release); <-deploymentDone }()
	base := &fakeRunner{}
	var runnerMu sync.Mutex
	runner := functionRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "network ls") {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		runnerMu.Lock()
		defer runnerMu.Unlock()
		return base.Run(ctx, args...)
	})
	a := &API{Config: c, Store: store, Swarm: Swarm{runner, c}, Token: "api-token", WebhookToken: "webhook-token"}
	handler := a.Handler()
	deployment := httptest.NewRequest("POST", "/api/v1/docker-webhook", strings.NewReader(`{"repository":{"repo_name":"org/demo"},"push_data":{"tag":"v1.0.0"}}`))
	deployment.Header.Set("Authorization", "Bearer webhook-token")
	go func() { defer close(deploymentDone); handler.ServeHTTP(httptest.NewRecorder(), deployment) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("deployment did not start")
	}
	request := httptest.NewRequest("PUT", "/api/v1/routes/demo", strings.NewReader(`{"v1.0.0":100}`))
	request.Header.Set("Authorization", "Bearer api-token")
	done := make(chan int, 1)
	go func() { w := httptest.NewRecorder(); handler.ServeHTTP(w, request); done <- w.Code }()
	select {
	case code := <-done:
		if code != 204 {
			t.Fatal("route failed", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deployment blocked traffic update")
	}
}
