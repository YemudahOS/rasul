package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var nodeIDRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,63}$`)

func workerRemovalCheck(ctx context.Context, swarm Swarm, id string, apps []App) (workerNode, error) {
	nodes, err := swarm.Nodes(ctx)
	if err != nil {
		return workerNode{}, fmt.Errorf("Cannot load Swarm nodes. Check the manager connection")
	}
	var node workerNode
	for _, candidate := range nodes {
		if candidate.ID == id {
			node = candidate
			break
		}
	}
	if node.ID == "" {
		return node, fmt.Errorf("Worker no longer exists. Refresh node inventory")
	}
	if node.Role != "worker" {
		return node, fmt.Errorf("Manager nodes cannot be removed from this dashboard")
	}
	var assigned []string
	for _, app := range apps {
		if app.NodeHostname == node.Hostname {
			assigned = append(assigned, app.Name)
		}
	}
	if len(assigned) > 0 {
		return node, fmt.Errorf("Worker is assigned to %s. Reassign or remove these applications before removing the worker", strings.Join(assigned, ", "))
	}
	b, err := swarm.Runner.Run(ctx, "docker", "node", "ps", "--filter", "desired-state=running", "--format", "{{json .}}", id)
	if err != nil {
		return node, fmt.Errorf("Cannot verify tasks on this worker")
	}
	if len(strings.Fields(string(b))) > 0 {
		monitoringOnly := true
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var task struct{ Name string }
			if json.Unmarshal([]byte(line), &task) != nil || !strings.HasPrefix(task.Name, monitorServiceName(id)+".") {
				monitoringOnly = false
			}
		}
		if monitoringOnly {
			verifier := API{Swarm: swarm}
			if owned, err := verifier.monitorServiceExists(ctx, id); err == nil && owned {
				return node, nil
			}
		}
		return node, fmt.Errorf("Worker still has scheduled tasks. Migrate or remove its services before removing it")
	}
	return node, nil
}

func leaveWorker(ctx context.Context, worker Runner, id string, before ...func() error) error {
	b, err := worker.Run(ctx, "docker", "info", "--format", "{{json .Swarm}}")
	if err != nil {
		return fmt.Errorf("Cannot access Docker on this worker. Check SSH credentials")
	}
	var status struct {
		NodeID, LocalNodeState string
		ControlAvailable       bool
	}
	if json.Unmarshal(b, &status) != nil {
		return fmt.Errorf("Worker returned an unreadable Docker status")
	}
	if status.ControlAvailable || status.NodeID != id || status.LocalNodeState != "active" {
		return fmt.Errorf("SSH server does not match the selected active Swarm worker. No changes were made")
	}
	for _, hook := range before {
		if err := hook(); err != nil {
			return err
		}
	}
	if _, err = worker.Run(ctx, "docker", "swarm", "leave"); err != nil {
		return fmt.Errorf("Worker could not leave the Swarm. Refresh inventory before retrying")
	}
	return nil
}

func (a *API) removeWorker(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if a.Workers == nil {
		http.Error(w, "Worker configuration unavailable", 503)
		return
	}
	id := r.PathValue("node")
	if !nodeIDRE.MatchString(id) {
		http.Error(w, "Select a valid Swarm node ID", 400)
		return
	}
	var in struct {
		connectionInput
		Confirm bool `json:"confirm"`
	}
	if decode(w, r, &in) != nil || !in.Confirm {
		http.Error(w, "Confirm worker removal before continuing", 400)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "A deployment or cluster update is running. Try again shortly.", 409)
		return
	}
	defer a.deployMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	node, err := workerRemovalCheck(ctx, a.Swarm, id, a.workerApps())
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	if node.State != "down" {
		if in.Password == "" {
			http.Error(w, "Enter SSH credentials so the worker can leave the Swarm before removal", 400)
			return
		}
		dir := filepath.Dir(a.Workers.path)
		onboarding := &ManagerConnection{path: filepath.Join(dir, "worker-removal.json"), config: Config{KnownHosts: filepath.Join(dir, "worker-hosts")}}
		c, temp, err := onboarding.candidate(in.connectionInput)
		if err != nil {
			http.Error(w, "Provide a valid worker SSH address, username, port and password", 400)
			return
		}
		defer os.RemoveAll(temp)
		cleanup := func() error {
			if a.Monitor == nil {
				return nil
			}
			a.Monitor.mu.Lock()
			_, installed := a.Monitor.disk.Workers[id]
			a.Monitor.mu.Unlock()
			if !installed {
				return nil
			}
			if err := a.uninstallMonitoring(ctx, SSH{c}, id); err != nil {
				return err
			}
			return a.Monitor.revoke(id)
		}
		if err = leaveWorker(ctx, SSH{c}, id, cleanup); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		// Wait for the manager to observe the leave; never force-remove a live node.
		observed := false
		for attempt := 0; attempt < 10; attempt++ {
			nodes, err := a.Swarm.Nodes(ctx)
			if err != nil {
				break
			}
			found := false
			for _, n := range nodes {
				if n.ID == id {
					found = true
					observed = n.Role == "worker" && n.State == "down"
					break
				}
			}
			if !found {
				w.WriteHeader(204)
				return
			}
			if observed {
				break
			}
			select {
			case <-ctx.Done():
				http.Error(w, "Worker left, but manager confirmation timed out. Refresh inventory before retrying.", 504)
				return
			case <-time.After(time.Second):
			}
		}
		if !observed {
			http.Error(w, "Worker left, but the manager has not marked it Down yet. Refresh inventory and retry removal.", 409)
			return
		}
	}
	if a.Monitor != nil {
		if err := a.uninstallMonitoring(ctx, nil, id); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		if err := a.Monitor.revoke(id); err != nil {
			http.Error(w, "Cannot revoke monitoring identity. Retry removal after checking state permissions.", 500)
			return
		}
	}
	if _, err = a.Swarm.Runner.Run(ctx, "docker", "node", "rm", id); err != nil {
		log.Printf("worker removal failed node=%s: %v", id, err)
		http.Error(w, "Cannot remove worker record. Refresh inventory; it must be Down before removal.", 409)
		return
	}
	log.Printf("removed worker node=%s hostname=%s", id, node.Hostname)
	w.WriteHeader(204)
}
