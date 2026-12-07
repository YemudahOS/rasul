package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMonitoringInstallAndReady(t *testing.T) {
	target := cluster{namespace: "hub-test", switchRelease: "switch-test", timeout: time.Minute}
	installed := false
	target.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		switch {
		case program == "helm" && strings.Contains(cmd, "list --all"):
			return []byte(`[{"namespace":"hub-test","name":"switch-test","chart":"mojaloop-16.0.0","status":"deployed"}]`), nil
		case program == "helm" && strings.Contains(cmd, "upgrade --install"):
			for _, expected := range []string{"--version " + monitoringVersion, "--atomic --wait", "--namespace monitoring"} {
				if !strings.Contains(cmd, expected) {
					t.Errorf("Helm arguments missing %q", expected)
				}
			}
			for _, expected := range []string{`"kind":"ServiceMonitor"`, `"app.kubernetes.io/instance":"switch-test"`, `"matchNames":["hub-test"]`, `"fallbackScrapeProtocol":"PrometheusText0.0.4"`, "rasul-mojaloop-hub-dashboard", "hostNetwork: false", "retention: 7d", "storage: 10Gi", "size: 2Gi"} {
				if !strings.Contains(string(input), expected) {
					t.Errorf("monitoring values missing %q", expected)
				}
			}
			installed = true
			return nil, nil
		case strings.HasSuffix(cmd, "/api/v1/targets?state=active"):
			return []byte(`{"status":"success","data":{"activeTargets":[{"labels":{"rasul_scope":"hub","namespace":"hub-test","service":"switch-test-quoting-service"},"health":"up"}]}}`), nil
		case strings.HasSuffix(cmd, "/api/health"):
			return []byte(`{"database":"ok"}`), nil
		default:
			t.Fatalf("unexpected command %s %s", program, cmd)
			return nil, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := target.setupMonitoring(ctx, hubMonitoring, func(string) {}); err != nil || !installed {
		t.Fatalf("setupMonitoring installed=%t: %v", installed, err)
	}
	if !json.Valid([]byte(monitoringDashboard)) {
		t.Fatal("invalid embedded Grafana dashboard")
	}
}

func TestDFSPMonitoringUsesOnlyLocalAdapter(t *testing.T) {
	target := cluster{namespace: "mojaloop", switchRelease: "switch", timeout: time.Minute}
	values, err := target.monitoringHelmValues(dfspMonitoring)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"fullnameOverride: rasul-dfsp-monitoring", "fullnameOverride: rasul-dfsp-grafana", "kubernetes.io/metadata.name: dfsp-monitoring",
		`"rasul.mojaloop.io/monitoring":"dfsp-adapter"`, `"matchNames":["rasul-dfsp-adapter"]`, `"targetPort":4004`, `"replacement":"dfsp"`,
	} {
		if !strings.Contains(string(values), expected) {
			t.Errorf("DFSP values missing %q", expected)
		}
	}
	if strings.Contains(string(values), "centralledger-service") || strings.Contains(string(values), "rasul-mojaloop-hub") {
		t.Error("DFSP values include Hub metrics or dashboard")
	}
	if !json.Valid([]byte(dfspMonitoringDashboard)) {
		t.Fatal("invalid embedded DFSP Grafana dashboard")
	}
	target.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		if program == "helm" && strings.Contains(cmd, "list --all") {
			// A DFSP install does not require the Hub switch to exist.
			return []byte("[]"), nil
		}
		if program == "helm" && strings.Contains(cmd, "upgrade --install rasul-dfsp-monitoring") && strings.Contains(cmd, "--namespace dfsp-monitoring") {
			return nil, nil
		}
		if strings.Contains(cmd, "dfsp-monitoring/services/http:rasul-dfsp-monitoring-prometheus:9090/proxy") {
			return []byte(`{"status":"success","data":{"activeTargets":[{"labels":{"rasul_scope":"hub","namespace":"mojaloop","service":"switch-service"},"health":"up"},{"labels":{"rasul_scope":"dfsp","namespace":"rasul-dfsp-adapter","service":"scheme-adapter-metrics"},"health":"up"}]}}`), nil
		}
		if strings.Contains(cmd, "dfsp-monitoring/services/http:rasul-dfsp-grafana:80/proxy/api/health") {
			return []byte(`{"database":"ok"}`), nil
		}
		t.Fatalf("unexpected command %s %s", program, cmd)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := target.setupMonitoring(ctx, dfspMonitoring, func(string) {}); err != nil {
		t.Fatal(err)
	}
	targets, err := target.monitoringTargets(ctx, dfspMonitoring)
	if err != nil || len(targets) != 1 || targets[0].Service != "scheme-adapter-metrics" {
		t.Fatalf("DFSP targets: %+v, %v", targets, err)
	}
}

func TestDFSPMonitoringDashboardRoutes(t *testing.T) {
	const origin = "http://127.0.0.1:9080"
	const password = "test-dashboard-password"
	hub := cluster{run: func(_ context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
		t.Fatal("DFSP dashboard accessed the Hub cluster")
		return nil, nil
	}}
	d := newDashboard(context.Background(), hub, password)
	d.role = roleDFSP
	d.roleFile = filepath.Join(t.TempDir(), "dashboard-role.json")
	d.dfsp = cluster{run: func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" || !strings.Contains(strings.Join(args, " "), "-n dfsp-monitoring get secret rasul-dfsp-grafana") {
			t.Fatalf("unexpected command: %s %v", program, args)
		}
		return []byte(`{"data":{"admin-user":"YWRtaW4=","admin-password":"dGVzdC1wYXNzd29yZA=="}}`), nil
	}}
	h := d.routes()
	send := func(method, path, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+path, strings.NewReader(payload))
		r.SetBasicAuth("operator", password)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, check := range []struct{ path, want string }{
		{"/", `data-scope="dfsp"`}, {"/monitoring.js", "checkAccess"},
		{"/api/monitoring", `"canInstall":false`}, {"/api/forwards", `[{"id":"grafana","state":"stopped"}]`},
	} {
		w := send(http.MethodGet, check.path, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), check.want) {
			t.Errorf("%s: HTTP %d, wanted %q", check.path, w.Code, check.want)
		}
	}
	if w := send(http.MethodPost, "/api/forwards/toolkit", `{"action":"start"}`); w.Code != http.StatusBadRequest {
		t.Errorf("DFSP dashboard could start a Hub forward: HTTP %d", w.Code)
	}
	if w := send(http.MethodPost, "/api/monitoring/credentials", "{}"); w.Code != http.StatusOK {
		t.Errorf("local DFSP Grafana credentials: HTTP %d", w.Code)
	}
}

func TestDFSPMonitoringCanInstallWithoutHelm(t *testing.T) {
	const participant = "Winaggregator"
	const origin = "http://127.0.0.1:9080"
	const password = "test-dashboard-password"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newDashboard(ctx, cluster{timeout: time.Minute}, password)
	d.role, d.roleFile = roleDFSP, filepath.Join(t.TempDir(), "role.json")
	if err := writeSettings(d.dfspSettingsPath(), dfspAdapterSettings{DFSP: participant}); err != nil {
		t.Fatal(err)
	}
	d.dfsp.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" {
			t.Fatalf("monitoring status tried to run %s before installation", program)
		}
		switch cmd := strings.Join(args, " "); {
		case strings.Contains(cmd, "get namespace rasul-dfsp-adapter"):
			return []byte(`{"metadata":{"labels":{"rasul.mojaloop.io/dfsp":"Winaggregator"}},"status":{"phase":"Active"}}`), nil
		case strings.Contains(cmd, "get deployment scheme-adapter"):
			return []byte(`{"metadata":{"labels":{"rasul.mojaloop.io/dfsp":"Winaggregator","rasul.mojaloop.io/backend":"real"}},"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
		default:
			t.Fatalf("unexpected Kubernetes command: %s", cmd)
			return nil, nil
		}
	}
	d.dfspBootstrap = &ubuntuSetup{find: func(name string) (string, error) {
		if name != "helm" {
			t.Fatalf("unexpected tool lookup: %s", name)
		}
		return "", os.ErrNotExist
	}}
	req := httptest.NewRequest(http.MethodGet, origin+"/api/monitoring", nil)
	req.SetBasicAuth("operator", password)
	w := httptest.NewRecorder()
	d.routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"missing"`) || !strings.Contains(w.Body.String(), `"canInstall":true`) {
		t.Fatalf("fresh DFSP monitoring status: HTTP %d %s", w.Code, w.Body)
	}
}

func TestMonitoringAccessAndCredentials(t *testing.T) {
	const origin = "http://127.0.0.1:9080"
	const password = "test-dashboard-password"
	c := cluster{namespace: "mojaloop"}
	c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" || !strings.Contains(strings.Join(args, " "), "get secret rasul-grafana") {
			t.Errorf("unexpected command %s %v", program, args)
		}
		return []byte(`{"data":{"admin-user":"YWRtaW4=","admin-password":"dGVzdC1wYXNzd29yZA=="}}`), nil
	}
	d := newDashboard(context.Background(), c, password)
	d.environmentFile = filepath.Join(t.TempDir(), "environment-test.json")
	d.publicOrigin, _ = parsePublicOrigin("https://rasul.example.test")
	handler := d.routes()
	post := func(path, data string, authenticated, sameOrigin bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(data))
		if authenticated {
			r.SetBasicAuth("operator", password)
		}
		if sameOrigin {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	path := "/api/monitoring/credentials"
	if got := post(path, "{}", false, true); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated credentials responded with %d", got.Code)
	}
	if got := post(path, "{}", true, false); got.Code != http.StatusForbidden {
		t.Fatalf("cross-origin credentials responded with %d", got.Code)
	}
	if got := post(path, "{}", true, true); got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(got.Body.String(), "test-password") {
		t.Fatalf("authenticated credentials responded with %d", got.Code)
	}
	if got := post("/api/monitoring/access", `{"url":"https://rasul.example.test"}`, true, true); got.Code != http.StatusBadRequest {
		t.Fatalf("dashboard origin accepted as Grafana origin: %d", got.Code)
	}
	if got := post("/api/monitoring/access", `{"url":""}`, true, true); got.Code != http.StatusOK {
		t.Fatalf("clearing Grafana address responded with %d", got.Code)
	}
}
