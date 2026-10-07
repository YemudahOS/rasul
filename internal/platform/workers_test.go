package platform

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerAssignmentPersistenceAndValidation(t *testing.T) {
	a := dashboardAPI(t)
	path := filepath.Join(t.TempDir(), "workers.json")
	var err error
	a.Workers, err = openWorkers(a.Config, path)
	if err != nil {
		t.Fatal(err)
	}
	a.Swarm.Runner = functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "docker node ls -q" {
			return []byte("node-1"), nil
		}
		host := args[len(args)-1]
		role, state, availability := "worker", "ready", "active"
		if host == "manager" {
			role = "manager"
		}
		if host == "drained" {
			availability = "drain"
		}
		if host == "node-1" {
			host = "orange-worker"
		}
		return []byte(fmt.Sprintf(`[{"ID":"node-1","Description":{"Hostname":%q},"Spec":{"Role":%q,"Availability":%q},"Status":{"State":%q,"Addr":"192.0.2.5"}}]`, host, role, availability, state)), nil
	})
	handler := a.Handler()
	call := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			r.Header.Set("Authorization", "Bearer "+a.Token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := call("PUT", "/api/v1/workers/demo", `{"node_hostname":"orange-worker"}`, false); w.Code != 401 {
		t.Fatal("unauthorized assignment accepted")
	}
	for _, host := range []string{"manager", "drained"} {
		if w := call("PUT", "/api/v1/workers/demo", fmt.Sprintf(`{"node_hostname":%q}`, host), true); w.Code != 409 {
			t.Fatal("invalid worker accepted")
		}
	}
	if w := call("PUT", "/api/v1/workers/demo", `{"node_hostname":"orange-worker"}`, true); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	restored, err := openWorkers(a.Config, path)
	if err != nil {
		t.Fatal(err)
	}
	a.Workers = restored
	app, _ := a.Config.App("demo")
	if a.workerApp(app).NodeHostname != "orange-worker" {
		t.Fatal("saved placement not applied")
	}
	if w := call("GET", "/api/v1/dashboard", "", true); !strings.Contains(w.Body.String(), `"node_hostname":"orange-worker"`) {
		t.Fatal("dashboard did not reflect saved worker")
	}
	a.Store.history = ReleaseHistory{"demo": {"v1.0.0": []Release{{Service: "existing"}}}}
	if w := call("PUT", "/api/v1/workers/demo", `{"node_hostname":"other-worker"}`, true); w.Code != 409 {
		t.Fatal("unsafe migration accepted")
	}
	a.Swarm.Runner = functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
		if args[len(args)-1] != "orange-worker" {
			t.Fatal("deployment ignored saved worker")
		}
		return nil, fmt.Errorf("preflight unavailable")
	})
	r := httptest.NewRequest("POST", "/api/v1/docker-webhook", strings.NewReader(fmt.Sprintf(`{"repository":{"repo_name":%q},"push_data":{"tag":%q}}`, app.Repository, app.Tags[0])))
	a.WebhookToken = "webhook"
	r.Header.Set("Authorization", "Bearer webhook")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 409 {
		t.Fatal("expected worker preflight failure")
	}
}

func TestJoinWorkerUsesManagerTokenAndProtectsOtherClusters(t *testing.T) {
	secret := "SWMTKN-private-test-token"
	manager := Swarm{Runner: functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		if strings.Contains(command, "RemoteManagers") {
			return []byte(`[{"Addr":"165.22.124.181:2377"}]`), nil
		}
		if strings.Contains(command, "join-token") {
			return []byte(secret), nil
		}
		if command == "docker node ls -q" {
			return []byte("same-cluster-node"), nil
		}
		return []byte(`[{"ID":"same-cluster-node","Description":{"Hostname":"worker"},"Spec":{"Role":"worker","Availability":"active"},"Status":{"State":"ready"}}]`), nil
	})}
	joined := false
	worker := functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "info" {
			return []byte(`{"LocalNodeState":"inactive"}`), nil
		}
		if len(args) != 6 || args[1] != "swarm" || args[2] != "join" || args[4] != secret || args[5] != "165.22.124.181:2377" {
			t.Fatal("wrong join command")
		}
		joined = true
		return nil, nil
	})
	if err := joinWorkerSwarm(context.Background(), manager, worker); err != nil || !joined {
		t.Fatal("worker was not joined", err)
	}
	for _, node := range []string{"same-cluster-node", "other-cluster-node"} {
		mutated := false
		active := functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
			if args[1] != "info" {
				mutated = true
			}
			return []byte(fmt.Sprintf(`{"LocalNodeState":"active","NodeID":%q}`, node)), nil
		})
		err := joinWorkerSwarm(context.Background(), manager, active)
		if mutated || (node == "same-cluster-node" && err != nil) || (node == "other-cluster-node" && err == nil) {
			t.Fatal("existing cluster membership not protected")
		}
	}
	failing := functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "info" {
			return []byte(`{"LocalNodeState":"inactive"}`), nil
		}
		return nil, fmt.Errorf("failure containing %s", secret)
	})
	if err := joinWorkerSwarm(context.Background(), manager, failing); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("join token leaked")
	}
}

func TestJoinDiagnosticsRedactTokens(t *testing.T) {
	secret := "SWMTKN-private-complete-test-token"
	err := fmt.Errorf("connection to 165.22.124.181:2377 refused; token %s; truncated SWMTKN-private-complete", secret)
	detail := redactJoinError(err, secret)
	if strings.Contains(detail, "SWMTKN-") || !strings.Contains(detail, "2377 refused") {
		t.Fatal("join diagnostics leaked token or lost cause")
	}
}

func TestPartialWorkerJoinIsNotRepeated(t *testing.T) {
	for _, state := range []string{"pending", "error"} {
		worker := functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
			if args[1] != "info" {
				t.Fatal("partial join was mutated")
			}
			return []byte(fmt.Sprintf(`{"LocalNodeState":%q,"Error":"context deadline exceeded"}`, state)), nil
		})
		if err := joinWorkerSwarm(context.Background(), Swarm{}, worker); err == nil || !strings.Contains(err.Error(), "partial join") {
			t.Fatal("partial join guidance missing")
		}
	}
}
