package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WorkerSettings struct {
	mu         sync.RWMutex
	path       string
	placements map[string]string
}

var joinTokenPattern = regexp.MustCompile(`SWMTKN-[A-Za-z0-9_-]+`)

func redactJoinError(err error, token string) string {
	message := strings.ReplaceAll(err.Error(), token, "[redacted join token]")
	message = joinTokenPattern.ReplaceAllString(message, "[redacted join token]")
	if len(message) > 2048 {
		message = message[:2048]
	}
	return message
}

type workerNode struct {
	ID           string `json:"id"`
	Hostname     string `json:"hostname"`
	Address      string `json:"address"`
	Role         string `json:"role"`
	State        string `json:"state"`
	Availability string `json:"availability"`
}

func openWorkers(c Config, path string) (*WorkerSettings, error) {
	s := &WorkerSettings{path: path, placements: map[string]string{}}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &s.placements); err != nil {
		return nil, err
	}
	for name, host := range s.placements {
		if _, ok := c.App(name); !ok {
			delete(s.placements, name)
			continue
		}
		if !nodeHostnameRE.MatchString(host) {
			return nil, fmt.Errorf("invalid saved worker assignment for %s", name)
		}
	}
	return s, nil
}
func (a *API) workerApp(app App) App {
	if a.Workers != nil {
		a.Workers.mu.RLock()
		defer a.Workers.mu.RUnlock()
		if host, ok := a.Workers.placements[app.Name]; ok {
			app.NodeHostname = host
		}
	}
	return app
}
func (a *API) workerApps() []App {
	configured := a.currentConfig().Apps
	apps := make([]App, len(configured))
	for i, app := range configured {
		apps[i] = a.workerApp(app)
	}
	return apps
}

func (s Swarm) Nodes(ctx context.Context) ([]workerNode, error) {
	b, err := s.Runner.Run(ctx, "docker", "node", "ls", "-q")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(b))
	if len(ids) == 0 {
		return []workerNode{}, nil
	}
	args := append([]string{"docker", "node", "inspect"}, ids...)
	b, err = s.Runner.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID          string
		Description struct{ Hostname string }
		Status      struct{ State, Addr string }
		Spec        struct{ Role, Availability string }
	}
	if err = json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("invalid node inventory")
	}
	result := make([]workerNode, 0, len(raw))
	for _, n := range raw {
		result = append(result, workerNode{n.ID, n.Description.Hostname, n.Status.Addr, n.Spec.Role, n.Status.State, n.Spec.Availability})
	}
	return result, nil
}

func (a *API) workerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("DELETE /api/v1/workers/{node}", a.removeWorker)
	mux.HandleFunc("POST /api/v1/workers/join", a.joinWorker)
	mux.HandleFunc("GET /api/v1/workers", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		nodes, err := a.Swarm.Nodes(ctx)
		if err != nil {
			log.Printf("worker inventory: %v", err)
			http.Error(w, "Cannot load Swarm nodes. Connect the manager first, then retry.", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"nodes": nodes, "apps": a.workerApps()})
	})
	mux.HandleFunc("PUT /api/v1/workers/{app}", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		if a.Workers == nil {
			http.Error(w, "Worker configuration unavailable", 503)
			return
		}
		var in struct {
			Hostname string `json:"node_hostname"`
		}
		if decode(w, r, &in) != nil || !nodeHostnameRE.MatchString(in.Hostname) {
			http.Error(w, "Select an exact worker hostname", 400)
			return
		}
		if !a.deployMu.TryLock() {
			http.Error(w, "Deployment or connection update in progress. Try again shortly.", 409)
			return
		}
		defer a.deployMu.Unlock()
		a.mu.Lock()
		defer a.mu.Unlock()
		app, ok := a.currentConfig().App(r.PathValue("app"))
		if !ok {
			http.Error(w, "Unknown application", 404)
			return
		}
		app = a.workerApp(app)
		_, history := a.Store.Releases()
		if in.Hostname != app.NodeHostname && len(history[app.Name]) > 0 {
			http.Error(w, "This application has deployed revisions. Moving them requires a planned migration; its worker assignment cannot be changed here.", 409)
			return
		}
		app.NodeHostname = in.Hostname
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if err := a.Swarm.Worker(ctx, app); err != nil {
			http.Error(w, "Select a worker that belongs to this Swarm and is Ready and Active. Managers cannot be selected.", 409)
			return
		}
		s := a.Workers
		s.mu.Lock()
		defer s.mu.Unlock()
		next := map[string]string{}
		for name, host := range s.placements {
			next[name] = host
		}
		next[app.Name] = in.Hostname
		b, _ := json.Marshal(next)
		if err := writeWorkerSettings(s.path, b); err != nil {
			log.Printf("worker settings: %v", err)
			http.Error(w, "Cannot persist worker settings. Check state volume permissions.", 500)
			return
		}
		s.placements = next
		w.WriteHeader(204)
	})
}

func (a *API) joinWorker(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if a.Workers == nil {
		http.Error(w, "Worker configuration unavailable", 503)
		return
	}
	var in connectionInput
	if decode(w, r, &in) != nil || in.Password == "" {
		http.Error(w, "Provide the worker address, SSH username, port, and password", 400)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "A deployment or cluster update is running. Try again shortly.", 409)
		return
	}
	defer a.deployMu.Unlock()
	// Worker passwords are temporary. Only remembered host identities persist.
	stateDir := filepath.Dir(a.Workers.path)
	onboarding := &ManagerConnection{path: filepath.Join(stateDir, "worker-onboarding.json"), config: Config{KnownHosts: filepath.Join(stateDir, "worker-hosts")}}
	c, dir, err := onboarding.candidate(in)
	if err != nil {
		http.Error(w, "Invalid worker address or SSH password", 400)
		return
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	worker := SSH{c}
	if err := joinWorkerSwarm(ctx, a.Swarm, worker); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	// Preserve pins even though the SSH password is discarded.
	if b, e := os.ReadFile(c.KnownHosts); e == nil {
		if e = writeWorkerSettings(filepath.Join(stateDir, "worker-hosts"), b); e != nil {
			http.Error(w, "Worker joined, but its host identity could not be saved. Check state permissions and refresh inventory before retrying.", 500)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	result := map[string]string{"status": "joined"}
	if a.Monitor != nil {
		if _, err := a.provisionMonitoring(ctx, worker, ""); err != nil {
			result["monitoring_error"] = err.Error()
		} else {
			result["monitoring"] = "installed"
		}
	}
	json.NewEncoder(w).Encode(result)
}

func joinWorkerSwarm(ctx context.Context, manager Swarm, worker Runner) error {
	b, err := worker.Run(ctx, "docker", "info", "--format", "{{json .Swarm}}")
	if err != nil {
		return fmt.Errorf("Cannot access Docker on the worker. Check SSH login and Docker permissions")
	}
	var status struct {
		NodeID, LocalNodeState, Error string
		ControlAvailable              bool
	}
	if json.Unmarshal(b, &status) != nil {
		return fmt.Errorf("Worker returned an unreadable Docker status")
	}
	if status.LocalNodeState == "active" {
		nodes, err := manager.Nodes(ctx)
		if err != nil {
			return fmt.Errorf("Cannot verify worker membership with the manager")
		}
		for _, n := range nodes {
			if n.ID == status.NodeID && n.Role == "worker" {
				return nil
			}
		}
		return fmt.Errorf("This server is already a manager or belongs to another Swarm. It will not be removed or rejoined automatically")
	}
	if status.LocalNodeState != "inactive" {
		if status.LocalNodeState == "error" || status.LocalNodeState == "pending" {
			return fmt.Errorf("Worker Swarm state is %s after a partial join. Check connectivity to the manager on TCP 2377, refresh node inventory, and resolve the existing join before retrying", status.LocalNodeState)
		}
		return fmt.Errorf("Worker Swarm state is not inactive; resolve it before joining")
	}
	b, err = manager.Runner.Run(ctx, "docker", "info", "--format", "{{json .Swarm.RemoteManagers}}")
	if err != nil {
		return fmt.Errorf("Cannot read the manager's advertised Swarm address")
	}
	var addresses []struct{ Addr string }
	if json.Unmarshal(b, &addresses) != nil || len(addresses) == 0 {
		return fmt.Errorf("Manager has no advertised Swarm address")
	}
	address := addresses[0].Addr
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.Atoi(port)
	if err != nil || net.ParseIP(host) == nil || portErr != nil || number < 1 || number > 65535 {
		return fmt.Errorf("Manager advertised an invalid Swarm address")
	}
	token, err := manager.Runner.Run(ctx, "docker", "swarm", "join-token", "-q", "worker")
	if err != nil {
		return fmt.Errorf("Cannot retrieve the worker join token from the manager")
	}
	secret := strings.TrimSpace(string(token))
	if !strings.HasPrefix(secret, "SWMTKN-") || strings.ContainsAny(secret, " \r\n\x00") {
		return fmt.Errorf("Manager returned an invalid worker join token")
	}
	// Redact complete and truncated token strings before surfacing diagnostics.
	if _, err = worker.Run(ctx, "docker", "swarm", "join", "--token", secret, address); err != nil {
		detail := redactJoinError(err, secret)
		log.Printf("worker join failed manager_address=%s: %s", address, detail)
		return fmt.Errorf("Worker join failed using manager %s: %s. Refresh node inventory before retrying; Docker may still be completing the join", address, detail)
	}
	return nil
}

func writeWorkerSettings(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".workers-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	err = f.Chmod(0600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}
