package platform

import (
	"com.rasul/internal/monitoring"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (a *API) monitoringRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/monitoring/reports", a.monitorReport)
	m.HandleFunc("GET /api/v1/monitoring", a.monitorView)
	m.HandleFunc("GET /api/v1/monitoring/workers/{node}", a.monitorHistory)
	m.HandleFunc("PUT /api/v1/monitoring/settings", a.monitorSettings)
	m.HandleFunc("POST /api/v1/monitoring/workers/{node}/install", a.installMonitoring)
	m.HandleFunc("POST /api/v1/monitoring/workers/{node}/containers/{container}/logs", a.monitorRequestLogs)
	m.HandleFunc("GET /api/v1/monitoring/logs/{request}", a.monitorLogs)
}
func (a *API) monitorAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return false
	}
	if a.Monitor == nil {
		http.Error(w, "Monitoring unavailable", 503)
		return false
	}
	return true
}
func validateReport(report monitoring.Report) error {
	if s := report.Security; s != nil {
		if len(s.Ports) > 1024 || len(s.Connections) > 512 || len(s.Events) > 200 || len(s.Sources) > 32 || s.ConnectionCount < 0 {
			return fmt.Errorf("security report exceeds collection bounds")
		}
		for _, p := range s.Ports {
			if p.Port < 0 || p.Port > 65535 || len(p.Address) > 64 || len(p.Process) > 128 || len(p.PID) > 16 || len(p.Inode) > 32 {
				return fmt.Errorf("invalid port inventory")
			}
		}
		for _, c := range s.Connections {
			if len(c.Local) > 128 || len(c.Remote) > 128 || len(c.State) > 32 || len(c.Protocol) > 8 {
				return fmt.Errorf("invalid connection inventory")
			}
		}
		for _, e := range s.Events {
			if len(e.ID) != 64 || !digestRE.MatchString("sha256:"+e.ID) || len(e.Message) > 512 || len(e.Source) > 64 || len(e.Destination) > 64 || e.Port < 0 || e.Port > 65535 || len(e.Kind) > 64 || len(e.Flow) > 64 {
				return fmt.Errorf("invalid security event")
			}
		}
	}
	if len(report.Logs) > 2 {
		return fmt.Errorf("too many log results")
	}
	for _, result := range report.Logs {
		if len(result.ID) != 64 || len(result.Text) > 32768 || len(result.Error) > 512 {
			return fmt.Errorf("invalid log result")
		}
	}
	h := report.Host
	if len(report.Containers) > 256 || len(report.Errors) > 16 || len(h.Filesystems) > 128 || len(h.Networks) > 128 || len(h.Disks) > 256 || len(h.Load) > 3 || h.MemoryUsed > h.MemoryTotal || h.SwapUsed > h.SwapTotal || h.Uptime < 0 || h.CPUs < 0 || h.CPUs > 65536 {
		return fmt.Errorf("invalid monitoring report")
	}
	if h.CPU != nil && (*h.CPU < 0 || *h.CPU > 100) {
		return fmt.Errorf("invalid CPU percentage")
	}
	if h.MemoryTotal == 0 && len(report.Errors) == 0 {
		return fmt.Errorf("missing host metrics")
	}
	for _, fs := range h.Filesystems {
		if len(fs.Mount) > 1024 || fs.Used > fs.Total || fs.Available > fs.Total || fs.InodesFree > fs.Inodes {
			return fmt.Errorf("invalid filesystem metrics")
		}
	}
	for _, n := range h.Networks {
		if len(n.Name) > 128 || n.RXRate < 0 || n.TXRate < 0 {
			return fmt.Errorf("invalid network metrics")
		}
	}
	for _, d := range h.Disks {
		if len(d.Name) > 128 || d.ReadRate < 0 || d.WriteRate < 0 {
			return fmt.Errorf("invalid disk metrics")
		}
	}
	seen := map[string]bool{}
	for _, c := range report.Containers {
		if len(c.ID) != 64 || !digestRE.MatchString("sha256:"+c.ID) || seen[c.ID] || len(c.Name) > 512 || len(c.Image) > 2048 || len(c.Service) > 256 || len(c.Error) > 2048 || c.Restarts < 0 || len(c.Probe.Error) > 512 {
			return fmt.Errorf("invalid container metrics")
		}
		seen[c.ID] = true
		if c.CPU != nil && (*c.CPU < 0 || *c.CPU > 6553600) {
			return fmt.Errorf("invalid container CPU")
		}
	}
	for _, err := range report.Errors {
		if len(err) > 2048 {
			return fmt.Errorf("invalid collector error")
		}
	}
	return nil
}
func (a *API) monitorReport(w http.ResponseWriter, r *http.Request) {
	if a.Monitor == nil {
		http.Error(w, "Monitoring unavailable", 503)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || len(token) != 64 {
		http.Error(w, "unauthorized", 401)
		return
	}
	var report monitoring.Report
	if decode(w, r, &report) != nil || !nodeIDRE.MatchString(report.NodeID) {
		http.Error(w, "Invalid report", 400)
		return
	}
	hash := sha256.Sum256([]byte(token))
	encoded := hex.EncodeToString(hash[:])
	m := a.Monitor
	m.mu.Lock()
	worker, ok := m.disk.Workers[report.NodeID]
	if !ok || worker.Status == "revoked" || subtle.ConstantTimeCompare([]byte(encoded), []byte(worker.TokenHash)) != 1 {
		m.mu.Unlock()
		http.Error(w, "unauthorized", 401)
		return
	}
	now := time.Now().UTC()
	if now.Sub(m.lastReport[report.NodeID]) < 5*time.Second {
		m.mu.Unlock()
		http.Error(w, "Report interval too short", 429)
		return
	}
	if err := validateReport(report); err != nil {
		m.mu.Unlock()
		http.Error(w, err.Error(), 400)
		return
	}
	for id, request := range m.logs {
		if now.Sub(request.Created) > 3*time.Minute {
			delete(m.logs, id)
		}
	}
	for _, result := range report.Logs {
		request, ok := m.logs[result.ID]
		if ok && request.Node == report.NodeID {
			request.Ready = true
			request.Text = result.Text
			request.Error = result.Error
			m.logs[result.ID] = request
		}
	}
	report.Logs = nil // Logs are ephemeral and never written to monitoring history.
	// Freshness is measured by receipt time, not the worker's clock.
	report.Time = now
	previous := worker
	worker.Report = &report
	worker.LastSeen = now
	worker.Status = "reporting"
	worker.Error = ""
	if len(report.Errors) > 0 {
		worker.Status = "degraded"
		worker.Error = strings.Join(report.Errors, "; ")
	}
	m.disk.Workers[report.NodeID] = worker
	if err := m.saveLocked(); err != nil {
		m.disk.Workers[report.NodeID] = previous
		m.mu.Unlock()
		http.Error(w, "Cannot persist monitoring report", 500)
		return
	}
	point := monitorPoint{Time: now, Host: report.Host}
	for _, c := range report.Containers {
		if c.State == "running" {
			point.Running++
		}
		if c.Health == "unhealthy" || c.Probe.State == "not_responding" || c.Probe.State == "http_error" {
			point.Unhealthy++
		}
	}
	points := trimHistory(append(m.history[report.NodeID], point), now)
	if err := m.appendHistory(report.NodeID, point); err != nil {
		m.mu.Unlock()
		http.Error(w, "Cannot persist monitoring history", 500)
		return
	}
	if err := m.ingestSecurity(report, previous.Report, now); err != nil {
		m.mu.Unlock()
		http.Error(w, "Cannot persist security events", 500)
		return
	}
	m.history[report.NodeID] = points
	m.lastReport[report.NodeID] = now
	probes := make(map[string]string, len(m.disk.Probes))
	for k, v := range m.disk.Probes {
		probes[k] = v
	}
	logRequests := []monitoring.LogRequest{}
	for _, request := range m.logs {
		if request.Node == report.NodeID && !request.Ready && len(logRequests) < 2 {
			logRequests = append(logRequests, request.Request)
		}
	}
	m.mu.Unlock()
	reply := monitoring.Reply{Services: []monitoring.ServiceProbe{}, Logs: logRequests}
	c := a.currentConfig()
	_, history := a.Store.Releases()
	for _, app := range c.Apps {
		path, configured := probes[app.Name]
		if !configured {
			path = "/"
		}
		for _, tag := range app.Tags {
			if !channel(tag) {
				reply.Services = append(reply.Services, monitoring.ServiceProbe{Service: ServiceName(app, tag), App: app.Name, Tag: tag, Port: app.Port, Path: path})
			}
			for _, revision := range history[app.Name][tag] {
				reply.Services = append(reply.Services, monitoring.ServiceProbe{Service: revision.Service, App: app.Name, Tag: tag, Port: app.Port, Path: path})
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(reply)
}
func (a *API) monitorSettings(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	var in struct {
		Endpoint, Image string
		Probes          map[string]string
	}
	if decode(w, r, &in) != nil || !monitoring.ValidEndpoint(in.Endpoint) || !monitorImageRE.MatchString(in.Image) {
		http.Error(w, "Provide an HTTPS origin and a valid agent image reference", 400)
		return
	}
	if in.Probes == nil {
		in.Probes = map[string]string{}
	}
	if len(in.Probes) > 1000 {
		http.Error(w, "Too many probes", 400)
		return
	}
	c := a.currentConfig()
	for app, path := range in.Probes {
		if _, ok := c.App(app); !ok || len(path) > 512 || (path != "" && (!strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\r\n?#"))) {
			http.Error(w, "Probe paths must be local HTTP paths for configured applications", 400)
			return
		}
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := m.disk
	m.disk.Endpoint, m.disk.Image, m.disk.Probes = strings.TrimRight(in.Endpoint, "/"), in.Image, in.Probes
	if err := m.saveLocked(); err != nil {
		m.disk = previous
		http.Error(w, "Cannot persist monitoring settings", 500)
		return
	}
	w.WriteHeader(204)
}
func (a *API) monitorView(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	nodes, services, tasks, inventoryError := a.monitorInventory(r.Context())
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	workers := []map[string]any{}
	seen := map[string]bool{}
	add := func(node workerNode) {
		seen[node.ID] = true
		entry, ok := m.disk.Workers[node.ID]
		status := "not_installed"
		if ok {
			status = entry.Status
			if !entry.LastSeen.IsZero() && time.Since(entry.LastSeen) > monitoring.StaleAfter && status != "revoked" && status != "failed" {
				status = "stale"
			}
			if entry.LastSeen.IsZero() && status == "awaiting_report" && time.Since(entry.Installed) > monitoring.StaleAfter {
				status = "stale"
				entry.Error = "Agent has not reported. Check its task status, outbound HTTPS, and the report address"
			}
		}
		workers = append(workers, map[string]any{"node": node, "status": status, "error": entry.Error, "last_seen": entry.LastSeen, "report": entry.Report})
	}
	for _, node := range nodes {
		if node.Role == "worker" {
			add(node)
		}
	}
	for id, entry := range m.disk.Workers {
		if !seen[id] && entry.Status != "revoked" {
			hostname := entry.Hostname
			if hostname == "" {
				hostname = id
			}
			add(workerNode{ID: id, Hostname: hostname, Address: entry.Address, Role: "worker", State: "unknown", Availability: "unknown"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"endpoint": m.disk.Endpoint, "image": m.disk.Image, "probes": m.disk.Probes, "workers": workers, "services": services, "tasks": tasks, "inventory_error": inventoryError, "retention_hours": 24, "stale_after_seconds": 60})
}
func (a *API) monitorHistory(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	id := r.PathValue("node")
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.disk.Workers[id]; !ok {
		http.Error(w, "Monitoring worker not found", 404)
		return
	}
	duration := time.Hour
	switch r.URL.Query().Get("range") {
	case "6h":
		duration = 6 * time.Hour
	case "24h":
		duration = 24 * time.Hour
	case "", "1h":
	default:
		http.Error(w, "Select 1h, 6h or 24h", 400)
		return
	}
	points := trimHistory(m.history[id], time.Now())
	selected := []monitorPoint{}
	for _, point := range points {
		if point.Time.After(time.Now().Add(-duration)) {
			selected = append(selected, point)
		}
	}
	stride := (len(selected) + 179) / 180
	if stride < 1 {
		stride = 1
	}
	out := []monitorPoint{}
	for i := 0; i < len(selected); i += stride {
		out = append(out, selected[i])
	}
	if len(selected) > 0 && (len(out) == 0 || out[len(out)-1].Time != selected[len(selected)-1].Time) {
		out = append(out, selected[len(selected)-1])
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
