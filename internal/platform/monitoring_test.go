package platform

import (
	"com.rasul/internal/monitoring"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func monitoringAPI(t *testing.T) (*API, monitoring.AgentConfig) {
	t.Helper()
	a := dashboardAPI(t)
	var err error
	a.Monitor, err = openMonitor(filepath.Join(t.TempDir(), "monitoring.json"), "https://monitor.example.com", "yemudah/rasul:latest")
	if err != nil {
		t.Fatal(err)
	}
	config, err := a.Monitor.register("node-1")
	if err != nil {
		t.Fatal(err)
	}
	a.Swarm.Runner = functionRunner(func(context.Context, ...string) ([]byte, error) { return nil, fmt.Errorf("manager unavailable") })
	return a, config
}
func validMonitorReport(id string) monitoring.Report {
	cpu := 25.0
	return monitoring.Report{NodeID: id, Time: time.Now().Add(24 * time.Hour), Host: monitoring.Host{CPU: &cpu, CPUs: 4, MemoryTotal: 1000, MemoryUsed: 300, Filesystems: []monitoring.Filesystem{}, Networks: []monitoring.Network{}, Disks: []monitoring.DiskIO{}}, Containers: []monitoring.Container{{ID: strings.Repeat("a", 64), Name: "app", State: "running", Health: "healthy", Probe: monitoring.Probe{State: "responding"}}}, Errors: []string{}}
}
func monitorCall(a *API, method, path, token string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, strings.NewReader(string(b)))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
func TestMonitoringIdentityHistoryAndRevocation(t *testing.T) {
	a, config := monitoringAPI(t)
	report := validMonitorReport(config.NodeID)
	if w := monitorCall(a, "GET", "/api/v1/monitoring", "wrong", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", a.Token, report); w.Code != 401 {
		t.Fatal("API token used as agent token", w.Code)
	}
	report.NodeID = "other-node"
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 401 {
		t.Fatal("cross-worker report accepted", w.Code)
	}
	report.NodeID = config.NodeID
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if a.Monitor.disk.Workers[config.NodeID].LastSeen.After(time.Now().Add(time.Minute)) {
		t.Fatal("worker controlled freshness timestamp")
	}
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 429 {
		t.Fatal("report flood accepted", w.Code)
	}
	reloaded, err := openMonitor(a.Monitor.path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.history[config.NodeID]) != 1 || reloaded.disk.Workers[config.NodeID].Report.Host.MemoryUsed != 300 {
		t.Fatal("metrics did not persist")
	}
	b, _ := os.ReadFile(a.Monitor.path)
	if strings.Contains(string(b), config.Token) {
		t.Fatal("raw credential persisted on control")
	}
	a.Monitor.mu.Lock()
	entry := a.Monitor.disk.Workers[config.NodeID]
	entry.LastSeen = time.Now().Add(-2 * time.Minute)
	a.Monitor.disk.Workers[config.NodeID] = entry
	a.Monitor.mu.Unlock()
	if w := monitorCall(a, "GET", "/api/v1/monitoring", a.Token, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"stale"`) || strings.Contains(w.Body.String(), "token_hash") {
		t.Fatal("staleness or credential filtering failed", w.Body.String())
	}
	if err := a.Monitor.revoke(config.NodeID); err != nil {
		t.Fatal(err)
	}
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 401 {
		t.Fatal("revoked worker accepted", w.Code)
	}
}
func TestMonitoringBoundsLogsAndSettings(t *testing.T) {
	a, config := monitoringAPI(t)
	report := validMonitorReport(config.NodeID)
	report.Host.MemoryUsed = 2000
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 400 {
		t.Fatal("invalid metrics accepted", w.Code)
	}
	report.Host.MemoryUsed = 300
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 200 {
		t.Fatal(w.Code)
	}
	w := monitorCall(a, "POST", "/api/v1/monitoring/workers/node-1/containers/"+report.Containers[0].ID+"/logs", a.Token, map[string]any{})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var request struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &request)
	a.Monitor.lastReport[config.NodeID] = time.Time{}
	report.Logs = []monitoring.LogResult{{ID: request.ID, Text: "test-sensitive-log-line"}}
	if w := monitorCall(a, "POST", "/api/v1/monitoring/reports", config.Token, report); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := monitorCall(a, "GET", "/api/v1/monitoring/logs/"+request.ID, a.Token, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "test-sensitive-log-line") {
		t.Fatal("logs unavailable", w.Code)
	}
	disk, _ := os.ReadFile(a.Monitor.path)
	if strings.Contains(string(disk), "test-sensitive-log-line") {
		t.Fatal("container logs persisted")
	}
	if w := monitorCall(a, "PUT", "/api/v1/monitoring/settings", a.Token, map[string]any{"endpoint": "http://unsafe.example.com", "image": "yemudah/rasul:latest"}); w.Code != 400 {
		t.Fatal("insecure report endpoint accepted", w.Code)
	}
	if w := monitorCall(a, "PUT", "/api/v1/monitoring/settings", a.Token, map[string]any{"endpoint": "https://valid.example.com", "image": "yemudah/rasul:latest", "probes": map[string]string{"demo": "//evil.example"}}); w.Code != 400 {
		t.Fatal("nonlocal probe accepted", w.Code)
	}
	points := make([]monitorPoint, monitoringPoints+100)
	for i := range points {
		points[i].Time = time.Now()
	}
	if len(trimHistory(points, time.Now())) != monitoringPoints {
		t.Fatal("history is not bounded")
	}
}

type installRunner struct {
	calls    [][]string
	input    []byte
	failPull bool
}

func (r *installRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	r.calls = append(r.calls, args)
	switch {
	case slices.Contains(args, "info"):
		return []byte(`{"NodeID":"node-1","LocalNodeState":"active"}`), nil
	case slices.Contains(args, "pull"):
		if r.failPull {
			return nil, fmt.Errorf("registry unavailable")
		}
		return nil, nil
	case slices.Contains(args, "-monitor-version"):
		return []byte("rasul-monitor-v1"), nil
	case slices.Contains(args, "image"):
		return []byte(`["yemudah/rasul@sha256:` + strings.Repeat("a", 64) + `"]`), nil
	default:
		return nil, fmt.Errorf("unexpected command %v", args)
	}
}
func (r *installRunner) RunInput(_ context.Context, b []byte, args ...string) ([]byte, error) {
	r.calls = append(r.calls, args)
	r.input = append([]byte(nil), b...)
	return nil, nil
}
func TestAutomaticMonitoringInstallationAndFailureIsolation(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			a, _ := monitoringAPI(t)
			a.Swarm.Config = testConfig()
			created := false
			a.Swarm.Runner = functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				switch {
				case cmd == "docker node ls -q":
					return []byte("node-1"), nil
				case strings.Contains(cmd, "node inspect"):
					return []byte(`[{"ID":"node-1","Description":{"Hostname":"worker-one"},"Spec":{"Role":"worker","Availability":"active"},"Status":{"State":"ready"}}]`), nil
				case strings.Contains(cmd, "network ls"):
					return []byte("rasul"), nil
				case strings.Contains(cmd, "network inspect"):
					return []byte(`[{"Driver":"overlay","Scope":"swarm","Labels":{"rasul.managed":"true"},"Options":{"encrypted":""}}]`), nil
				case strings.Contains(cmd, "service ls"):
					return nil, nil
				case strings.Contains(cmd, "service create"):
					created = true
					for _, required := range []string{"node.id==node-1", "rasul.monitoring=true", "--read-only", "--cap-drop"} {
						if !slices.Contains(args, required) {
							t.Fatal("unsafe monitor placement", args)
						}
					}
					if slices.Contains(args, "--publish") || strings.Contains(cmd, "--privileged") {
						t.Fatal("monitor opens privileged listener")
					}
					return nil, nil
				default:
					t.Fatal("unexpected manager mutation", args)
					return nil, nil
				}
			})
			worker := &installRunner{failPull: fail}
			_, err := a.provisionMonitoring(context.Background(), worker, "node-1")
			if fail {
				if err == nil || created || a.Monitor.disk.Workers["node-1"].Status != "failed" {
					t.Fatal("failed install not isolated", err)
				}
				return
			}
			if err != nil || !created {
				t.Fatal("automatic install failed", err)
			}
			var config monitoring.AgentConfig
			if json.Unmarshal(worker.input, &config) != nil || len(config.Token) != 64 {
				t.Fatal("private config not transferred")
			}
			for _, args := range worker.calls {
				if strings.Contains(strings.Join(args, " "), config.Token) {
					t.Fatal("credential leaked into process arguments")
				}
			}
			if a.Monitor.disk.Workers["node-1"].Status != "awaiting_report" {
				t.Fatal("installation claimed healthy before a report")
			}
		})
	}
}
