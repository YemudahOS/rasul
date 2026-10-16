package platform

import (
	"com.rasul/internal/monitoring"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"sort"
	"time"
)

func (a *API) securityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/security", a.securityView)
	mux.HandleFunc("PUT /api/v1/security/settings", a.securitySettings)
	mux.HandleFunc("PUT /api/v1/security/alerts/{alert}", a.securityAlertStatus)
	mux.HandleFunc("POST /api/v1/security/workers/{node}/baseline", a.securityBaseline)
	mux.HandleFunc("POST /api/v1/security/workers/{node}/sensor", a.securitySensor)
}
func (a *API) securityView(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	published := []json.RawMessage{}
	inventoryError := ""
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if b, err := a.Swarm.Runner.Run(ctx, "docker", "service", "ls", "--format", "{{json .}}"); err == nil {
		published, _ = monitorLines(b, 1000)
	} else {
		inventoryError = "Swarm published-port inventory is unavailable"
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trimSecurity(time.Now())
	workers := []map[string]any{}
	for id, worker := range m.disk.Workers {
		if worker.Status == "revoked" {
			continue
		}
		var sample *monitoring.SecuritySample
		if worker.Report != nil {
			sample = worker.Report.Security
		}
		hostname := worker.Hostname
		if hostname == "" {
			hostname = id
		}
		containers := []monitoring.Container{}
		if worker.Report != nil {
			containers = worker.Report.Containers
		}
		workers = append(workers, map[string]any{"id": id, "hostname": hostname, "address": worker.Address, "fresh": !worker.LastSeen.IsZero() && time.Since(worker.LastSeen) < monitoring.StaleAfter, "sample": sample, "containers": containers, "sensor": m.security.Sensors[id]})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i]["id"].(string) < workers[j]["id"].(string) })
	alerts := []securityAlert{}
	for _, alert := range m.security.Alerts {
		alerts = append(alerts, alert)
	}
	sort.Slice(alerts, func(i, j int) bool { return alerts[i].Last.After(alerts[j].Last) })
	events := append([]storedSecurityEvent{}, m.security.Events...)
	sort.Slice(events, func(i, j int) bool { return events[i].Time.After(events[j].Time) })
	settings := m.security.Settings
	configured := settings.Webhook != ""
	settings.Webhook = ""
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"workers": workers, "alerts": alerts, "events": events, "settings": settings, "webhook_configured": configured, "retention_days": 7, "detection_only": true, "published_services": published, "inventory_error": inventoryError})
}
func validSecuritySettings(s SecuritySettings) bool {
	if s.CPU < 1 || s.CPU > 100 || s.Memory < 1 || s.Memory > 100 || s.Disk < 1 || s.Disk > 100 || s.Failures < 2 || s.Failures > 1000 || s.ScanPorts < 3 || s.ScanPorts > 1000 || len(s.Allowlist) > 100 || len(s.Signatures) > 1000 || len(s.Maintenance) > 1000 || !monitorImageRE.MatchString(s.SensorImage) {
		return false
	}
	for _, entry := range s.Allowlist {
		if net.ParseIP(entry) == nil {
			if _, _, err := net.ParseCIDR(entry); err != nil {
				return false
			}
		}
	}
	for _, signature := range s.Signatures {
		if signature <= 0 {
			return false
		}
	}
	for id, until := range s.Maintenance {
		if !nodeIDRE.MatchString(id) || until.After(time.Now().Add(7*24*time.Hour)) {
			return false
		}
	}
	if s.Webhook != "" {
		u, err := url.Parse(s.Webhook)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return false
		}
	}
	return true
}
func (a *API) securitySettings(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	var input struct {
		SecuritySettings
		Webhook *string `json:"webhook"`
	}
	if decode(w, r, &input) != nil {
		http.Error(w, "Invalid security settings", 400)
		return
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	settings := input.SecuritySettings
	settings.Webhook = m.security.Settings.Webhook
	if input.Webhook != nil {
		settings.Webhook = *input.Webhook
	}
	if settings.Maintenance == nil {
		settings.Maintenance = map[string]time.Time{}
	}
	if !validSecuritySettings(settings) {
		http.Error(w, "Invalid thresholds, allowlist, maintenance window, sensor image, or HTTPS webhook", 400)
		return
	}
	previous := m.security.Settings
	m.security.Settings = settings
	if err := m.saveSecurityLocked(); err != nil {
		m.security.Settings = previous
		http.Error(w, "Cannot persist security settings", 500)
		return
	}
	w.WriteHeader(204)
}
func (a *API) securityAlertStatus(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	var input struct {
		Status string `json:"status"`
		Retry  bool   `json:"retry"`
	}
	if decode(w, r, &input) != nil || (input.Status != "acknowledged" && input.Status != "resolved" && input.Status != "open") {
		http.Error(w, "Choose open, acknowledged, or resolved", 400)
		return
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	alert, ok := m.security.Alerts[r.PathValue("alert")]
	if !ok {
		http.Error(w, "Alert is no longer retained", 410)
		return
	}
	previous := alert
	alert.Status = input.Status
	if input.Retry {
		alert.Attempts = 0
		alert.Delivered = false
		alert.Next = time.Now()
		alert.DeliveryError = ""
	}
	m.security.Alerts[alert.ID] = alert
	if err := m.saveSecurityLocked(); err != nil {
		m.security.Alerts[alert.ID] = previous
		http.Error(w, "Cannot save alert status", 500)
		return
	}
	w.WriteHeader(204)
}
func (a *API) securityBaseline(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	id := r.PathValue("node")
	worker, ok := m.disk.Workers[id]
	if !ok || worker.Report == nil || worker.Report.Security == nil || time.Since(worker.LastSeen) > monitoring.StaleAfter {
		http.Error(w, "A fresh port inventory is required to approve a baseline", 409)
		return
	}
	m.security.Baselines[id] = append([]monitoring.Port{}, worker.Report.Security.Ports...)
	if err := m.saveSecurityLocked(); err != nil {
		http.Error(w, "Cannot persist port baseline", 500)
		return
	}
	w.WriteHeader(204)
}
