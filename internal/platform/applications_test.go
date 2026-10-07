package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardApplicationsPersistAndProtectDeployments(t *testing.T) {
	a := dashboardAPI(t)
	a.ApplicationsPath = filepath.Join(t.TempDir(), "applications.json")
	a.Store.Path = filepath.Join(t.TempDir(), "routes.json")
	a.Store.targets, a.Store.latest, a.Store.history = Releases{}, Releases{}, ReleaseHistory{}
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	body := `{"name":"orders","repository":"team/orders","host":"orders.example.com","port":3000,"replicas":1,"tags":["stable","latest","testing"],"traffic_policy":"stable-first","default_weights":{"stable":80,"latest":15,"testing":5}}`
	if w := request("POST", "/api/v1/applications", body, "wrong"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request("POST", "/api/v1/applications", body, "api-token"); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(a.workerApps()) != 2 {
		t.Fatal("dashboard omitted new app")
	}
	a.WebhookToken = "hook-token"
	a.Swarm.Runner = functionRunner(func(context.Context, ...string) ([]byte, error) {
		t.Fatal("unassigned application reached Docker")
		return nil, nil
	})
	if w := request("POST", "/api/v1/docker-webhook", `{"repository":{"repo_name":"team/orders"},"push_data":{"tag":"stable"}}`, "hook-token"); w.Code != 409 {
		t.Fatal("unassigned application deployment allowed", w.Code)
	}
	restored, err := loadApplications(testConfig(), a.ApplicationsPath, a.Store.Path)
	if err != nil || len(restored.PushTargets("team/orders", "stable")) != 1 {
		t.Fatal("application did not persist", err)
	}
	if w := request("POST", "/api/v1/applications", body, "api-token"); w.Code != 409 {
		t.Fatal("duplicate accepted", w.Code)
	}
	duplicateHost := strings.Replace(body, `"name":"orders"`, `"name":"other"`, 1)
	if w := request("POST", "/api/v1/applications", duplicateHost, "api-token"); w.Code != 400 {
		t.Fatal("duplicate host accepted", w.Code)
	}
	app, _ := a.currentConfig().App("orders")
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := a.Store.Record(app.Name, "stable", Release{Service: RevisionServiceName(app, "stable", digest), Digest: digest}); err != nil {
		t.Fatal(err)
	}
	if w := request("DELETE", "/api/v1/applications/orders", "", "api-token"); w.Code != 409 {
		t.Fatal("deployed app removed", w.Code)
	}
	if w := request("DELETE", "/api/v1/applications/demo", "", "api-token"); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	restored, err = loadApplications(testConfig(), a.ApplicationsPath, a.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = OpenStore(a.Store.Path, restored); err != nil {
		t.Fatal("release state lost on restart", err)
	}
}

func TestApplicationMigrationAndEmptyPersistence(t *testing.T) {
	c := testConfig()
	c.Apps = []App{{Name: "funds-orange", Repository: "yemudah/funds-collection-service", Host: "orange.example.com", NodeHostname: "orange-worker", Port: 8080, Replicas: 1, Tags: []string{"stable", "latest", "testing"}}}
	dir := t.TempDir()
	state := filepath.Join(dir, "routes.json")
	path := filepath.Join(dir, "applications.json")
	migrated, err := loadApplications(c, path, state)
	if err != nil || len(migrated.Apps) != 0 {
		t.Fatal("unused default not removed", err)
	}
	migrated, err = loadApplications(c, path, state)
	if err != nil || len(migrated.Apps) != 0 {
		t.Fatal("empty workspace reseeded", err)
	}
	path = filepath.Join(dir, "used-applications.json")
	b, _ := json.Marshal(diskState{Version: 1, Routes: Routes{"funds-orange": {"stable": 100}}})
	if err := os.WriteFile(state, b, 0600); err != nil {
		t.Fatal(err)
	}
	retained, err := loadApplications(c, path, state)
	if err != nil || len(retained.Apps) != 1 {
		t.Fatal("active default lost", err)
	}
}

func TestRouterDiscoversDashboardApplications(t *testing.T) {
	c := testConfig()
	router := NewRouter(c)
	app := c.Apps[0]
	app.Name = "orders"
	app.Host = "orders.example.com"
	if err := router.UpdateSnapshot(RoutingSnapshot{Apps: []App{app}, Routes: Routes{}, Targets: Releases{}}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "http://orders.example.com/", nil))
	if w.Code != 503 {
		t.Fatal("new host was not discovered", w.Code)
	}
	if err := router.UpdateSnapshot(RoutingSnapshot{Apps: []App{}, Routes: Routes{}, Targets: Releases{}}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "http://orders.example.com/", nil))
	if w.Code != 404 {
		t.Fatal("removed app still routable", w.Code)
	}
}
