package platform

import (
	"com.rasul/internal/monitoring"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"time"
)

type SecuritySettings struct {
	CPU         float64              `json:"cpu"`
	Memory      float64              `json:"memory"`
	Disk        float64              `json:"disk"`
	Failures    int                  `json:"failures"`
	ScanPorts   int                  `json:"scan_ports"`
	Allowlist   []string             `json:"allowlist"`
	Signatures  []int                `json:"signatures"`
	Webhook     string               `json:"webhook,omitempty"`
	Maintenance map[string]time.Time `json:"maintenance"`
	SensorImage string               `json:"sensor_image"`
}
type securityAlert struct {
	ID            string    `json:"id"`
	Node          string    `json:"node"`
	Kind          string    `json:"kind"`
	Severity      string    `json:"severity"`
	Source        string    `json:"source,omitempty"`
	Message       string    `json:"message"`
	Status        string    `json:"status"`
	First         time.Time `json:"first"`
	Last          time.Time `json:"last"`
	Count         int       `json:"count"`
	Suppressed    bool      `json:"suppressed"`
	Delivered     bool      `json:"delivered"`
	Attempts      int       `json:"attempts"`
	Next          time.Time `json:"next"`
	DeliveryError string    `json:"delivery_error,omitempty"`
}
type storedSecurityEvent struct {
	monitoring.SecurityEvent
	Node string `json:"node"`
}
type sensorInstallation struct {
	Interface string    `json:"interface"`
	Image     string    `json:"image"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Updated   time.Time `json:"updated"`
	Rules     string    `json:"rules"`
}
type securityDisk struct {
	Settings  SecuritySettings              `json:"settings"`
	Alerts    map[string]securityAlert      `json:"alerts"`
	Events    []storedSecurityEvent         `json:"events"`
	Sensors   map[string]sensorInstallation `json:"sensors"`
	Baselines map[string][]monitoring.Port  `json:"baselines"`
}

func defaultSecurity() securityDisk {
	return securityDisk{Settings: SecuritySettings{CPU: 90, Memory: 90, Disk: 90, Failures: 8, ScanPorts: 12, Allowlist: []string{}, Signatures: []int{}, Maintenance: map[string]time.Time{}, SensorImage: "jasonish/suricata:8.0"}, Alerts: map[string]securityAlert{}, Events: []storedSecurityEvent{}, Sensors: map[string]sensorInstallation{}, Baselines: map[string][]monitoring.Port{}}
}
func (m *Monitor) loadSecurity() error {
	m.security = defaultSecurity()
	b, err := os.ReadFile(m.securityPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(b, &m.security); err != nil {
		return err
	}
	if m.security.Alerts == nil {
		m.security.Alerts = map[string]securityAlert{}
	}
	if m.security.Sensors == nil {
		m.security.Sensors = map[string]sensorInstallation{}
	}
	if m.security.Baselines == nil {
		m.security.Baselines = map[string][]monitoring.Port{}
	}
	if m.security.Settings.Maintenance == nil {
		m.security.Settings.Maintenance = map[string]time.Time{}
	}
	return nil
}
func (m *Monitor) securityPath() string { return m.path + ".security.json" }
func (m *Monitor) saveSecurityLocked() error {
	m.trimSecurity(time.Now())
	b, err := json.Marshal(m.security)
	if err != nil {
		return err
	}
	return writeWorkerSettings(m.securityPath(), b)
}
func (m *Monitor) trimSecurity(now time.Time) {
	out := []storedSecurityEvent{}
	for _, event := range m.security.Events {
		if event.Time.After(now.Add(-7 * 24 * time.Hour)) {
			out = append(out, event)
		}
	}
	if len(out) > 5000 {
		out = out[len(out)-5000:]
	}
	m.security.Events = out
	for id, alert := range m.security.Alerts {
		if alert.Last.Before(now.Add(-7 * 24 * time.Hour)) {
			delete(m.security.Alerts, id)
		}
	}
	for len(m.security.Alerts) > 1000 {
		oldest := ""
		var timestamp time.Time
		for id, alert := range m.security.Alerts {
			if oldest == "" || alert.Last.Before(timestamp) {
				oldest = id
				timestamp = alert.Last
			}
		}
		delete(m.security.Alerts, oldest)
	}
}
func (m *Monitor) sourceAllowed(source string) bool {
	ip := net.ParseIP(source)
	if ip == nil {
		return false
	}
	for _, entry := range m.security.Settings.Allowlist {
		if parsed := net.ParseIP(entry); parsed != nil && parsed.Equal(ip) {
			return true
		}
		if _, network, err := net.ParseCIDR(entry); err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}
func (m *Monitor) raise(node, kind, source, severity, message string, now time.Time) {
	hash := sha256.Sum256([]byte(node + "|" + kind + "|" + source))
	id := hex.EncodeToString(hash[:])
	alert, exists := m.security.Alerts[id]
	if !exists || alert.Status == "resolved" {
		alert = securityAlert{ID: id, Node: node, Kind: kind, Source: source, Severity: severity, Message: message, Status: "open", First: now, Next: now}
	}
	alert.Last = now
	alert.Count++
	alert.Message = message
	alert.Suppressed = m.security.Settings.Maintenance[node].After(now) || m.sourceAllowed(source)
	m.security.Alerts[id] = alert
}
func portKey(p monitoring.Port) string { return fmt.Sprintf("%s|%s|%d", p.Protocol, p.Address, p.Port) }
func (m *Monitor) ingestSecurity(report monitoring.Report, previous *monitoring.Report, now time.Time) error {
	if report.Security != nil {
		seen := map[string]bool{}
		for _, event := range m.security.Events {
			seen[event.Node+"|"+event.ID] = true
		}
		for _, event := range report.Security.Events {
			if seen[report.NodeID+"|"+event.ID] || event.Time.Before(now.Add(-10*time.Minute)) || event.Time.After(now.Add(5*time.Minute)) {
				continue
			}
			seen[report.NodeID+"|"+event.ID] = true
			m.security.Events = append(m.security.Events, storedSecurityEvent{SecurityEvent: event, Node: report.NodeID})
			if event.Kind == "suricata_alert" {
				ignored := false
				for _, signature := range m.security.Settings.Signatures {
					if signature == event.Signature {
						ignored = true
					}
				}
				if !ignored {
					severity := "medium"
					if event.Severity == 1 {
						severity = "high"
					}
					m.raise(report.NodeID, fmt.Sprintf("suricata_%d", event.Signature), event.Source, severity, event.Message, now)
				}
			}
		}
		baseline, exists := m.security.Baselines[report.NodeID]
		if !exists {
			m.security.Baselines[report.NodeID] = append([]monitoring.Port{}, report.Security.Ports...)
		} else {
			known := map[string]bool{}
			for _, p := range baseline {
				known[portKey(p)] = true
			}
			if previous != nil && previous.Security != nil {
				for _, p := range previous.Security.Ports {
					known[portKey(p)] = true
				}
			}
			for _, p := range report.Security.Ports {
				if !known[portKey(p)] {
					m.raise(report.NodeID, "new_port_"+portKey(p), "", "medium", fmt.Sprintf("New listener %s %s:%d (%s). Public reachability has not been verified", p.Protocol, p.Address, p.Port, p.Process), now)
				}
			}
		}
		failures := map[string]int{}
		ports := map[string]map[int]bool{}
		for _, event := range m.security.Events {
			if event.Node != report.NodeID || event.Time.Before(now.Add(-5*time.Minute)) || event.Source == "" {
				continue
			}
			if event.Kind == "ssh_failure" {
				failures[event.Source]++
			}
			if event.Kind == "firewall_block" && event.Port > 0 {
				if ports[event.Source] == nil {
					ports[event.Source] = map[int]bool{}
				}
				ports[event.Source][event.Port] = true
			}
		}
		for source, count := range failures {
			if count >= m.security.Settings.Failures {
				m.raise(report.NodeID, "suspected_brute_force", source, "high", fmt.Sprintf("%d SSH authentication failures in five minutes", count), now)
			}
		}
		for source, distinct := range ports {
			if len(distinct) >= m.security.Settings.ScanPorts {
				m.raise(report.NodeID, "suspected_scan", source, "high", fmt.Sprintf("Firewall rejected connections to %d distinct destination ports in five minutes", len(distinct)), now)
			}
		}
	}
	// Require three samples before resource-pressure alerts; container failures remain immediate.
	history := m.history[report.NodeID]
	if len(history) >= 2 {
		samples := []monitoring.Host{history[len(history)-2].Host, history[len(history)-1].Host, report.Host}
		highCPU, highMemory, highDisk := true, true, true
		for _, h := range samples {
			if h.CPU == nil || *h.CPU < m.security.Settings.CPU {
				highCPU = false
			}
			if h.MemoryTotal == 0 || 100*float64(h.MemoryUsed)/float64(h.MemoryTotal) < m.security.Settings.Memory {
				highMemory = false
			}
			pressure := false
			for _, fs := range h.Filesystems {
				if fs.Total > 0 && 100*float64(fs.Used)/float64(fs.Total) >= m.security.Settings.Disk {
					pressure = true
				}
			}
			if !pressure {
				highDisk = false
			}
		}
		for kind, high := range map[string]bool{"cpu_pressure": highCPU, "memory_pressure": highMemory, "disk_pressure": highDisk} {
			if high {
				m.raise(report.NodeID, kind, "", "medium", "Resource threshold exceeded across three monitoring samples", now)
			} else {
				m.resolveCondition(report.NodeID, kind, now)
			}
		}
	}
	for _, c := range report.Containers {
		kind := "container_" + c.ID
		if c.Health == "unhealthy" || c.Probe.State == "http_error" || c.Probe.State == "not_responding" || c.State == "restarting" {
			m.raise(report.NodeID, kind, "", "high", "Container "+c.Name+" is unhealthy or not responding", now)
		} else {
			m.resolveCondition(report.NodeID, kind, now)
		}
	}
	return m.saveSecurityLocked()
}
func (m *Monitor) resolveCondition(node, kind string, now time.Time) {
	hash := sha256.Sum256([]byte(node + "|" + kind + "|"))
	id := hex.EncodeToString(hash[:])
	if alert, ok := m.security.Alerts[id]; ok && alert.Status != "resolved" {
		alert.Status = "resolved"
		alert.Last = now
		m.security.Alerts[id] = alert
	}
}
