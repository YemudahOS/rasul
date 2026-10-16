package platform

import (
	"bufio"
	"com.rasul/internal/monitoring"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const monitoringRetention = 24 * time.Hour
const monitoringPoints = 5760

type monitorWorker struct {
	Hostname  string             `json:"hostname,omitempty"`
	Address   string             `json:"address,omitempty"`
	NodeID    string             `json:"node_id"`
	TokenHash string             `json:"token_hash,omitempty"`
	Status    string             `json:"status"`
	Error     string             `json:"error,omitempty"`
	Installed time.Time          `json:"installed"`
	LastSeen  time.Time          `json:"last_seen"`
	Report    *monitoring.Report `json:"report,omitempty"`
}
type monitorPoint struct {
	Time      time.Time       `json:"time"`
	Host      monitoring.Host `json:"host"`
	Running   int             `json:"running"`
	Unhealthy int             `json:"unhealthy"`
}
type monitorDisk struct {
	Endpoint string                   `json:"endpoint"`
	Image    string                   `json:"image"`
	Probes   map[string]string        `json:"probes"`
	Workers  map[string]monitorWorker `json:"workers"`
}
type Monitor struct {
	security   securityDisk
	mu         sync.Mutex
	path       string
	disk       monitorDisk
	history    map[string][]monitorPoint
	lastReport map[string]time.Time
	logs       map[string]monitorLog
}
type monitorLog struct {
	Request     monitoring.LogRequest
	Node        string
	Created     time.Time
	Ready       bool
	Text, Error string
}

func openMonitor(path, endpoint, image string) (*Monitor, error) {
	m := &Monitor{path: path, disk: monitorDisk{Endpoint: endpoint, Image: image, Probes: map[string]string{}, Workers: map[string]monitorWorker{}}, history: map[string][]monitorPoint{}, lastReport: map[string]time.Time{}}
	m.logs = map[string]monitorLog{}
	if err := m.loadSecurity(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &m.disk)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if m.disk.Endpoint != "" && !monitoring.ValidEndpoint(m.disk.Endpoint) {
		return nil, fmt.Errorf("monitoring endpoint must be an HTTPS origin")
	}
	if m.disk.Image == "" {
		m.disk.Image = "yemudah/rasul:latest"
	}
	if m.disk.Probes == nil {
		m.disk.Probes = map[string]string{}
	}
	if m.disk.Workers == nil {
		m.disk.Workers = map[string]monitorWorker{}
	}
	for id, worker := range m.disk.Workers {
		if !nodeIDRE.MatchString(id) || worker.NodeID != id {
			return nil, fmt.Errorf("invalid monitoring worker identity")
		}
		points, err := m.readHistory(id)
		if err != nil {
			return nil, err
		}
		m.history[id] = points
	}
	return m, nil
}
func (m *Monitor) saveLocked() error {
	b, err := json.Marshal(m.disk)
	if err != nil {
		return err
	}
	return writeWorkerSettings(m.path, b)
}
func (m *Monitor) readHistory(id string) ([]monitorPoint, error) {
	points := []monitorPoint{}
	now := time.Now().UTC()
	for _, date := range []time.Time{now.Add(-24 * time.Hour), now} {
		f, err := os.Open(m.historyPath(id, date))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 4096), 256<<10)
		for scanner.Scan() {
			var p monitorPoint
			if json.Unmarshal(scanner.Bytes(), &p) == nil {
				points = append(points, p)
			}
		}
		err = scanner.Err()
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return trimHistory(points, now), nil
}
func (m *Monitor) historyPath(id string, date time.Time) string {
	return filepath.Join(filepath.Dir(m.path), "monitor-history-"+id+"-"+date.UTC().Format("2006-01-02")+".jsonl")
}
func (m *Monitor) appendHistory(id string, point monitorPoint) error {
	f, err := os.OpenFile(m.historyPath(id, point.Time), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(point)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		for days := 2; days < 5; days++ {
			_ = os.Remove(m.historyPath(id, point.Time.Add(-time.Duration(days)*24*time.Hour)))
		}
	}
	return err
}
func trimHistory(points []monitorPoint, now time.Time) []monitorPoint {
	start := 0
	for start < len(points) && points[start].Time.Before(now.Add(-monitoringRetention)) {
		start++
	}
	if len(points)-start > monitoringPoints {
		start = len(points) - monitoringPoints
	}
	return append([]monitorPoint{}, points[start:]...)
}
func (m *Monitor) register(id string, nodes ...workerNode) (monitoring.AgentConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !monitoring.ValidEndpoint(m.disk.Endpoint) {
		return monitoring.AgentConfig{}, fmt.Errorf("Set an HTTPS monitoring report address first")
	}
	if !nodeIDRE.MatchString(id) {
		return monitoring.AgentConfig{}, fmt.Errorf("invalid worker identity")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return monitoring.AgentConfig{}, err
	}
	token := hex.EncodeToString(secret)
	hash := sha256.Sum256([]byte(token))
	previous, had := m.disk.Workers[id]
	w := previous
	w.NodeID = id
	if len(nodes) > 0 {
		w.Hostname = nodes[0].Hostname
		w.Address = nodes[0].Address
	}
	w.Status = "installing"
	w.Error = ""
	w.TokenHash = hex.EncodeToString(hash[:])
	w.Installed = time.Now().UTC()
	w.LastSeen = time.Time{}
	w.Report = nil
	m.disk.Workers[id] = w
	if err := m.saveLocked(); err != nil {
		if had {
			m.disk.Workers[id] = previous
		} else {
			delete(m.disk.Workers, id)
		}
		return monitoring.AgentConfig{}, err
	}
	return monitoring.AgentConfig{Endpoint: m.disk.Endpoint, Token: token, NodeID: id}, nil
}
func (m *Monitor) installation(id, status, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := m.disk.Workers[id]
	w := previous
	if status == "awaiting_report" && !w.LastSeen.IsZero() {
		status = "reporting"
	}
	w.Status, w.Error = status, message
	m.disk.Workers[id] = w
	if err := m.saveLocked(); err != nil {
		m.disk.Workers[id] = previous
		return err
	}
	return nil
}
func (m *Monitor) revoke(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous, ok := m.disk.Workers[id]
	if !ok {
		return nil
	}
	w := previous
	w.TokenHash = ""
	w.Status = "revoked"
	w.Report = nil
	m.disk.Workers[id] = w
	if err := m.saveLocked(); err != nil {
		m.disk.Workers[id] = previous
		return err
	}
	return nil
}
