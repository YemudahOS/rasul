package mojaloop

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"
)

const monitoringNamespace = "monitoring"
const monitoringRelease = "rasul-monitoring"
const monitoringChart = "kube-prometheus-stack"
const monitoringVersion = "87.0.0"
const monitoringRepo = "https://prometheus-community.github.io/helm-charts"
const grafanaService = "rasul-grafana"

var monitoredHubServices = []string{"centralledger-service", "ml-api-adapter-service", "quoting-service", "account-lookup-service"}

//go:embed monitoring-values.yaml
var monitoringValues []byte

//go:embed monitoring-dashboard.json
var monitoringDashboard string

//go:embed monitoring-dfsp-dashboard.json
var dfspMonitoringDashboard string

type monitoringProfile struct {
	Release, Namespace, Grafana, Scope string
	DFSP                               bool
}

var hubMonitoring = monitoringProfile{monitoringRelease, monitoringNamespace, grafanaService, "hub", false}
var dfspMonitoring = monitoringProfile{"rasul-dfsp-monitoring", "dfsp-monitoring", "rasul-dfsp-grafana", "dfsp", true}

var monitoringValuesTemplate = template.Must(template.New("monitoring values").Parse(string(monitoringValues)))

func (d *dashboard) registerMonitoringRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/monitoring", d.monitoringStatus)
	mux.HandleFunc("POST /api/monitoring/install", d.installMonitoring)
	mux.HandleFunc("POST /api/monitoring/access", d.saveMonitoringAccess)
	mux.HandleFunc("POST /api/monitoring/credentials", d.grafanaCredentials)
}

func (c cluster) monitoringHelmValues(profile monitoringProfile) ([]byte, error) {
	selector := map[string]any{
		"matchLabels": map[string]string{"app.kubernetes.io/instance": c.switchRelease},
		"matchExpressions": []map[string]any{{
			"key": "app.kubernetes.io/name", "operator": "In", "values": monitoredHubServices,
		}},
	}
	dashboardName, dashboardJSON := "rasul-mojaloop-hub", monitoringDashboard
	dashboardFile := "mojaloop-hub.json"
	targetNamespace, port := c.namespace, "http"
	var resources []map[string]any
	if profile.DFSP {
		dashboardName, dashboardJSON = "rasul-dfsp-adapter", dfspMonitoringDashboard
		dashboardFile = "rasul-dfsp-adapter.json"
		targetNamespace, port = dfspOperatorNamespace, "metrics"
		selector = map[string]any{"matchLabels": map[string]string{"rasul.mojaloop.io/monitoring": "dfsp-adapter"}}
		resources = dfspMetricsResources(profile.Namespace)
	}
	monitor := map[string]any{
		"apiVersion": "monitoring.coreos.com/v1", "kind": "ServiceMonitor",
		"metadata": map[string]any{"name": dashboardName, "namespace": profile.Namespace, "labels": map[string]string{"release": profile.Release}},
		"spec": map[string]any{
			"namespaceSelector":      map[string]any{"matchNames": []string{targetNamespace}},
			"selector":               selector,
			"fallbackScrapeProtocol": "PrometheusText0.0.4",
			"endpoints": []map[string]any{{
				"port": port, "path": "/metrics", "interval": "30s", "scrapeTimeout": "10s",
				"relabelings": []map[string]string{{"targetLabel": "rasul_scope", "replacement": profile.Scope}},
			}},
		},
	}
	dash := map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": dashboardName + "-dashboard", "namespace": profile.Namespace, "labels": map[string]string{"grafana_dashboard": "1"}},
		"data":     map[string]string{dashboardFile: dashboardJSON},
	}
	var result bytes.Buffer
	if err := monitoringValuesTemplate.Execute(&result, profile); err != nil {
		return nil, err
	}
	result.WriteString("\nextraManifests:\n")
	for _, resource := range append(resources, monitor, dash) {
		manifest, err := json.Marshal(resource)
		if err != nil {
			return nil, err
		}
		result.WriteString("  - ")
		result.Write(manifest)
		result.WriteByte('\n')
	}
	return result.Bytes(), nil
}

func (p monitoringProfile) releaseState(releases []release) string {
	for _, item := range releases {
		if item.Name == p.Release && item.Namespace == p.Namespace {
			if item.Chart != monitoringChart+"-"+monitoringVersion {
				return "conflict"
			}
			return item.Status
		}
	}
	return "missing"
}

func (p monitoringProfile) releaseScope() string {
	if p.DFSP {
		return p.Namespace
	}
	return ""
}

func (c cluster) setupMonitoring(ctx context.Context, profile monitoringProfile, progress func(string)) error {
	progress("Checking the monitoring release")
	releases, err := c.releases(ctx, profile.releaseScope())
	if err != nil {
		return err
	}
	if !profile.DFSP {
		if _, installed := c.hubDeploymentState(releases); !installed {
			return errors.New("deploy the Hub switch before installing monitoring")
		}
	}
	switch state := profile.releaseState(releases); state {
	case "missing", "failed", "deployed":
	default:
		return fmt.Errorf("monitoring release status is %s; inspect Helm status before retrying", state)
	}
	values, err := c.monitoringHelmValues(profile)
	if err != nil {
		return err
	}
	progress("Installing Grafana and Prometheus with persistent storage")
	_, err = c.run(ctx, values, "helm", "--kubeconfig", c.kubeconfig, "--kube-context", c.context,
		"upgrade", "--install", profile.Release, monitoringChart, "--repo", monitoringRepo, "--version", monitoringVersion,
		"--namespace", profile.Namespace, "--create-namespace", "--values", "-", "--atomic", "--wait", "--hide-notes", "--timeout", c.timeout.String())
	if err != nil {
		return fmt.Errorf("deploy monitoring: %w", err)
	}
	progress("Checking Grafana and Prometheus APIs")
	if err := c.waitMonitoring(ctx, profile); err != nil {
		return err
	}
	progress("Grafana is healthy and Prometheus has an active metrics target")
	return nil
}

type monitoringTarget struct {
	Service string `json:"service"`
	Health  string `json:"health"`
}

func (c cluster) monitoringProxy(ctx context.Context, namespace, service, port, endpoint string) ([]byte, error) {
	return c.kubectl(ctx, nil, "get", "--raw", "/api/v1/namespaces/"+namespace+"/services/http:"+service+":"+port+"/proxy"+endpoint)
}

func (c cluster) monitoringTargets(ctx context.Context, profile monitoringProfile) ([]monitoringTarget, error) {
	raw, err := c.monitoringProxy(ctx, profile.Namespace, profile.Release+"-prometheus", "9090", "/api/v1/targets?state=active")
	if err != nil {
		return nil, err
	}
	var result struct {
		Status string
		Data   struct {
			ActiveTargets []struct {
				Labels map[string]string
				Health string
			}
		}
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.Status != "success" {
		return nil, errors.New("Prometheus targets are unavailable")
	}
	targets := make([]monitoringTarget, 0, len(monitoredHubServices))
	namespace := c.namespace
	if profile.DFSP {
		namespace = dfspOperatorNamespace
	}
	for _, target := range result.Data.ActiveTargets {
		if target.Labels["rasul_scope"] == profile.Scope && target.Labels["namespace"] == namespace {
			targets = append(targets, monitoringTarget{target.Labels["service"], target.Health})
		}
	}
	slices.SortFunc(targets, func(a, b monitoringTarget) int { return strings.Compare(a.Service, b.Service) })
	return targets, nil
}

func (c cluster) grafanaHealthy(ctx context.Context, profile monitoringProfile) bool {
	raw, err := c.monitoringProxy(ctx, profile.Namespace, profile.Grafana, "80", "/api/health")
	var health struct{ Database string }
	return err == nil && json.Unmarshal(raw, &health) == nil && health.Database == "ok"
}

func (c cluster) waitMonitoring(ctx context.Context, profile monitoringProfile) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		targets, err := c.monitoringTargets(ctx, profile)
		if err == nil && slices.ContainsFunc(targets, func(target monitoringTarget) bool { return target.Health == "up" }) && c.grafanaHealthy(ctx, profile) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("Grafana or metrics scraping is still unhealthy; check Monitoring status")
		case <-time.After(4 * time.Second):
		}
	}
}

func (d *dashboard) installMonitoring(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid monitoring installation request"})
		return
	}
	target, profile := d.monitoringCluster()
	d.startOperation(w, "monitoring", "", "Starting monitoring setup", func(ctx context.Context, progress func(string)) error {
		if profile.DFSP {
			if !d.dfspReadyForMonitoring(ctx) {
				return errors.New("deploy and start the local DFSP adapter before installing monitoring")
			}
			if err := d.dfspBootstrap.prepareCluster(ctx, progress, true); err != nil {
				return err
			}
		}
		if err := target.setupMonitoring(ctx, profile, progress); err != nil {
			return err
		}
		d.activeForwards().set("grafana", "start")
		return nil
	})
}

func (d *dashboard) monitoringStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	target, profile := d.monitoringCluster()
	result := struct {
		State      string             `json:"state"`
		Grafana    bool               `json:"grafanaHealthy"`
		Prometheus bool               `json:"prometheusHealthy"`
		URL        string             `json:"url"`
		Targets    []monitoringTarget `json:"targets"`
		CanInstall bool               `json:"canInstall"`
	}{State: "missing", URL: d.monitoringURL()}
	if profile.DFSP {
		result.CanInstall = d.dfspReadyForMonitoring(ctx)
		if d.dfspBootstrap == nil {
			writeJSON(w, http.StatusOK, result)
			return
		}
		// DFSP adapter setup intentionally skips Helm. The monitoring install
		// prepares it when needed, so absence here is a clean first-run state.
		if _, err := d.dfspBootstrap.find("helm"); err != nil {
			writeJSON(w, http.StatusOK, result)
			return
		}
		if _, err := os.Stat(target.kubeconfig); errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, result)
			return
		}
	}
	releases, err := target.releases(ctx, profile.releaseScope())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not check the monitoring Helm release"})
		return
	}
	if !profile.DFSP {
		_, result.CanInstall = target.hubDeploymentState(releases)
	}
	result.State = profile.releaseState(releases)
	if result.State == "deployed" {
		targets, err := target.monitoringTargets(ctx, profile)
		result.Targets = targets
		result.Prometheus = err == nil
		result.Grafana = target.grafanaHealthy(ctx, profile)
	}
	writeJSON(w, http.StatusOK, result)
}

func (d *dashboard) grafanaCredentials(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Grafana credentials request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	target, profile := d.monitoringCluster()
	raw, err := target.kubectl(ctx, nil, "-n", profile.Namespace, "get", "secret", profile.Grafana, "-o", "json")
	var secret struct{ Data map[string][]byte }
	if err != nil || json.Unmarshal(raw, &secret) != nil || len(secret.Data["admin-password"]) == 0 || len(secret.Data["admin-user"]) == 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Grafana's initial credentials are unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"username": string(secret.Data["admin-user"]), "password": string(secret.Data["admin-password"])})
}

type monitoringAccess struct {
	URL         string `json:"url"`
	KeepForward bool   `json:"keepForward,omitempty"`
}

func (d *dashboard) monitoringAccess() monitoringAccess {
	path := d.monitoringSettingsPath()
	var settings monitoringAccess
	if path == "" {
		return settings
	}
	raw, err := os.ReadFile(path)
	if err == nil && json.Unmarshal(raw, &settings) == nil {
		if parsed, err := parsePublicOrigin(settings.URL); err == nil {
			settings.URL = parsed.url
			return settings
		}
	}
	return monitoringAccess{}
}

func (d *dashboard) monitoringURL() string {
	return d.monitoringAccess().URL
}

func (d *dashboard) monitoringSettingsPath() string {
	if d.currentRole() == roleDFSP {
		if d.roleFile == "" {
			return ""
		}
		return filepath.Join(filepath.Dir(d.roleFile), "dfsp-monitoring.json")
	}
	if d.environmentFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(d.environmentFile), strings.TrimSuffix(filepath.Base(d.environmentFile), ".json")+"-monitoring.json")
}

func (d *dashboard) saveMonitoringAccess(w http.ResponseWriter, r *http.Request) {
	var req struct{ URL string }
	path := d.monitoringSettingsPath()
	if !decodeRequest(w, r, &req) || path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read the Grafana HTTPS address"})
		return
	}
	address, err := d.validateMonitoringOrigin(req.URL, d.environment())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	settings := d.monitoringAccess()
	settings.URL = address
	if err := writeSettings(path, settings); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the Grafana HTTPS address"})
		return
	}
	if address != "" {
		d.activeForwards().set("grafana", "start")
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": address})
}

func (d *dashboard) validateMonitoringOrigin(address string, env environmentSettings) (string, error) {
	origin, err := parsePublicOrigin(strings.TrimSpace(address))
	if err != nil || (origin.host != "" && (origin.host == d.publicOrigin.host || origin.url == env.ToolkitURL || origin.url == env.MCMURL)) {
		return "", errors.New("use a separate HTTPS origin for Grafana")
	}
	return origin.url, nil
}
