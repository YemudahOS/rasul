package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testConfig() Config {
	return Config{Network: "rasul", Apps: []App{{Name: "demo", Repository: "org/demo", Host: "demo.example.com", Port: 8080, Replicas: 1, Tags: []string{"v1.0.0", "v1.1.0"}}}}
}
func TestStore(t *testing.T) {
	c := testConfig()
	p := filepath.Join(t.TempDir(), "routes.json")
	s, e := OpenStore(p, c)
	if e != nil {
		t.Fatal(e)
	}
	if e := s.Set("demo", map[string]int{"v1.0.0": 90, "v1.1.0": 10}); e != nil {
		t.Fatal("set", e)
	}
	if s.Set("demo", map[string]int{"v1.0.0": 99}) == nil {
		t.Fatal("accepted invalid total")
	}
	reloaded, e := OpenStore(p, c)
	if e != nil || reloaded.Snapshot()["demo"]["v1.0.0"] != 90 {
		t.Fatal("persistence", e)
	}
	s.Path = filepath.Join(t.TempDir(), "missing", "state")
	if s.Set("demo", map[string]int{"v1.1.0": 100}) == nil || s.Snapshot()["demo"]["v1.0.0"] != 90 {
		t.Fatal("failed write changed live routes")
	}
	_ = os.Remove(p)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestRoutingAndRollback(t *testing.T) {
	c := testConfig()
	r := NewRouter(c)
	counts := map[string]int{}
	r.transport = roundTrip(func(q *http.Request) (*http.Response, error) {
		counts[q.URL.Hostname()]++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if e := r.Update(Routes{"demo": {"v1.0.0": 90, "v1.1.0": 10}}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 10000; i++ {
		q := httptest.NewRequest("GET", "http://demo.example.com/a", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, q)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	n := counts[ServiceName(c.Apps[0], "v1.1.0")]
	if n < 750 || n > 1250 {
		t.Fatal("weighted routing", n)
	}
	counts = map[string]int{}
	r.Update(Routes{"demo": {"v1.0.0": 100, "v1.1.0": 0}})
	for i := 0; i < 50; i++ {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://demo.example.com", nil))
	}
	if counts[ServiceName(c.Apps[0], "v1.1.0")] != 0 {
		t.Fatal("rollback still routed to canary")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "http://unknown.example.com", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
func TestConcurrentSnapshots(t *testing.T) {
	r := NewRouter(testConfig())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				r.Update(Routes{"demo": {"v1.0.0": 100}})
				_ = r.snapshot.Load().Routes["demo"]
			}
		}()
	}
	wg.Wait()
}

type fakeRunner struct{ calls [][]string }

func (f *fakeRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	s := strings.Join(args, " ")
	switch {
	case strings.Contains(s, "network ls"):
		return []byte("rasul"), nil
	case strings.Contains(s, "network inspect"):
		return []byte(`[{"Driver":"overlay","Scope":"swarm","Labels":{"rasul.managed":"true"},"Options":{"encrypted":""}}]`), nil
	case strings.Contains(s, "service ps"):
		return []byte(`{"DesiredState":"Running","CurrentState":"Running 1 second ago"}`), nil
	case strings.Contains(s, "service ls"):
		return []byte(ServiceName(testConfig().Apps[0], "v1.0.0")), nil
	default:
		v := map[string]any{"Spec": map[string]any{"Mode": map[string]any{"Replicated": map[string]int{"Replicas": 1}}, "Labels": map[string]string{"rasul.managed": "true", "rasul.version": "v1.0.0"}, "TaskTemplate": map[string]any{"ContainerSpec": map[string]string{"Image": "org/demo:v1.0.0@sha256:abc"}}}, "ServiceStatus": map[string]int{"RunningTasks": 1, "DesiredTasks": 1}}
		b, _ := json.Marshal([]any{v})
		return b, nil
	}
}
func TestDuplicateDeployDoesNotMutate(t *testing.T) {
	f := &fakeRunner{}
	c := testConfig()
	if e := (Swarm{f, c}).Deploy(context.Background(), c.Apps[0], "v1.0.0"); e != nil {
		t.Fatal(e)
	}
	for _, args := range f.calls {
		for _, s := range args {
			if s == "create" || s == "update" {
				t.Fatal("duplicate mutated service")
			}
		}
	}
}
func TestWebhookAuth(t *testing.T) {
	a := &API{}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/docker-webhook", strings.NewReader(`{}`)))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
func TestNameCollision(t *testing.T) {
	a := testConfig().Apps[0]
	if ServiceName(a, "v1.0") == ServiceName(a, "v1-0") {
		t.Fatal("collision")
	}
	if quote("a'b") != "'a'\"'\"'b'" {
		t.Fatal("shell quoting")
	}
}
