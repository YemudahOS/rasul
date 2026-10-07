package platform

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualDeployOnlySelectedApplicationAndKeepsTraffic(t *testing.T) {
	c := testConfig()
	other := c.Apps[0]
	other.Name = "other"
	other.Host = "other.example.com"
	c.Apps = append(c.Apps, other)
	store, err := OpenStore(filepath.Join(t.TempDir(), "routes.json"), c)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	a := &API{Config: c, Store: store, Swarm: Swarm{runner, c}, Token: "api-token"}
	call := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/applications/demo/deploy", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		return w
	}
	if w := call("wrong", `{"tag":"v1.0.0"}`); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := call("api-token", `{"tag":"unknown"}`); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if len(runner.calls) > 0 {
		t.Fatal("rejected deployment reached Docker")
	}
	if w := call("api-token", `{"tag":"v1.0.0"}`); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	latest, history := store.Releases()
	if latest["demo"]["v1.0.0"].Service == "" || len(history["demo"]["v1.0.0"]) != 1 {
		t.Fatal("deployment was not recorded")
	}
	if len(latest["other"]) > 0 {
		t.Fatal("manual deployment affected another application")
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("deployment activated traffic")
	}
}
