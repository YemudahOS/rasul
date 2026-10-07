package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceRemovalProtectsTrafficAndCleansHistory(t *testing.T) {
	c := testConfig()
	app := c.Apps[0]
	app.Tags = []string{"stable", "latest", "testing"}
	c.Apps = []App{app}
	store, err := OpenStore(filepath.Join(t.TempDir(), "routes.json"), c)
	if err != nil {
		t.Fatal(err)
	}
	old := Release{Digest: "sha256:" + strings.Repeat("a", 64)}
	old.Service = RevisionServiceName(app, "stable", old.Digest)
	current := Release{Digest: "sha256:" + strings.Repeat("b", 64)}
	current.Service = RevisionServiceName(app, "stable", current.Digest)
	for _, revision := range []Release{old, current} {
		if err := store.Record(app.Name, "stable", revision); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetTargets(app.Name, map[string]int{"stable": 100}, map[string]Release{"stable": old}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	removed := false
	owned := true
	runner := functionRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		cmd := strings.Join(args, " ")
		switch {
		case strings.Contains(cmd, "service ls"):
			if removed {
				return nil, nil
			}
			return []byte(current.Service), nil
		case strings.Contains(cmd, "service inspect"):
			managed := "true"
			if !owned {
				managed = "false"
			}
			return json.Marshal([]any{map[string]any{"Spec": map[string]any{"Name": current.Service, "Labels": map[string]string{"rasul.app": app.Name, "rasul.managed": managed, "rasul.version": "stable", "rasul.digest": current.Digest}, "TaskTemplate": map[string]any{"ContainerSpec": map[string]string{"Image": app.Repository + "@" + current.Digest}}}}})
		case strings.Contains(cmd, "service rm"):
			removed = true
			return nil, nil
		default:
			t.Fatal("unexpected Docker command", args)
			return nil, nil
		}
	})
	a := &API{Config: c, Store: store, Swarm: Swarm{runner, c}, Token: "api-token"}
	request := func(name, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("DELETE", "/api/v1/services/"+name, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	if w := request(current.Service, "wrong"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(old.Service, "api-token"); w.Code != 409 {
		t.Fatal("active revision removed", w.Code)
	}
	if calls != 0 {
		t.Fatal("protected request reached Docker")
	}
	owned = false
	if w := request(current.Service, "api-token"); w.Code != 409 || removed {
		t.Fatal("unowned service removed", w.Code)
	}
	owned = true
	if w := request(current.Service, "api-token"); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if !removed {
		t.Fatal("Docker service not removed")
	}
	latest, history := store.Releases()
	if latest[app.Name]["stable"] != old || len(history[app.Name]["stable"]) != 1 {
		t.Fatal("removed revision remains in history")
	}
	if store.Routing().Targets[app.Name]["stable"] != old {
		t.Fatal("active route changed")
	}
	if _, err := OpenStore(store.Path, c); err != nil {
		t.Fatal("cleanup did not persist", err)
	}
}

func TestServiceRemovalRetryAfterStateSaveFailure(t *testing.T) {
	c := testConfig()
	app := c.Apps[0]
	store, err := OpenStore(filepath.Join(t.TempDir(), "routes.json"), c)
	if err != nil {
		t.Fatal(err)
	}
	revision := Release{Service: ServiceName(app, "v1.0.0")}
	if err := store.Record(app.Name, "v1.0.0", revision); err != nil {
		t.Fatal(err)
	}
	a := &API{Config: c, Store: store, Token: "api-token", Swarm: Swarm{Config: c, Runner: functionRunner(func(context.Context, ...string) ([]byte, error) { return nil, nil })}}
	req := httptest.NewRequest("DELETE", "/api/v1/services/"+revision.Service, nil)
	req.Header.Set("Authorization", "Bearer api-token")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != 204 || store.knowsService(revision.Service) {
		t.Fatal("absent service metadata could not be cleaned", w.Code)
	}
}
