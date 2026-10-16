package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var monitorImageRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./:_-]{0,220}(@sha256:[a-f0-9]{64})?$`)

type inputRunner interface {
	Runner
	RunInput(context.Context, []byte, ...string) ([]byte, error)
}

func monitorServiceName(id string) string { return "rasul-monitor-" + id }

func (a *API) provisionMonitoring(ctx context.Context, worker inputRunner, expected string) (string, error) {
	if a.Monitor == nil {
		return "", fmt.Errorf("Monitoring is unavailable")
	}
	b, err := worker.Run(ctx, "docker", "info", "--format", "{{json .Swarm}}")
	if err != nil {
		return "", fmt.Errorf("Cannot identify this worker")
	}
	var status struct {
		NodeID, LocalNodeState string
		ControlAvailable       bool
	}
	if json.Unmarshal(b, &status) != nil || !nodeIDRE.MatchString(status.NodeID) || status.LocalNodeState != "active" || status.ControlAvailable || (expected != "" && status.NodeID != expected) {
		return "", fmt.Errorf("SSH host is not the selected active worker")
	}
	nodes, err := a.Swarm.Nodes(ctx)
	if err != nil {
		return "", fmt.Errorf("Cannot verify worker membership")
	}
	found := false
	var identity workerNode
	for _, node := range nodes {
		if node.ID == status.NodeID && node.Role == "worker" && node.State == "ready" && node.Availability == "active" {
			found = true
			identity = node
		}
	}
	if !found {
		return "", fmt.Errorf("Worker must be Ready and Active in this manager's Swarm before monitoring can be installed")
	}
	config, err := a.Monitor.register(status.NodeID, identity)
	if err != nil {
		return status.NodeID, err
	}
	m := a.Monitor
	m.mu.Lock()
	image := m.disk.Image
	m.mu.Unlock()
	fail := func(message string) (string, error) {
		_ = m.installation(status.NodeID, "failed", message)
		return status.NodeID, fmt.Errorf("%s", message)
	}
	if !monitorImageRE.MatchString(image) {
		return fail("Invalid monitoring image reference")
	}
	if _, err = worker.Run(ctx, "docker", "pull", image); err != nil {
		return fail("Cannot pull monitoring image. Check registry access and the configured image reference")
	}
	b, err = worker.Run(ctx, "docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--entrypoint", "/data/bin/rasul", image, "-monitor-version")
	if err != nil || strings.TrimSpace(string(b)) != "rasul-monitor-v1" {
		return fail("This image does not support monitoring. Publish the new Rasul image, then retry installation")
	}
	// Use the digest checked on the worker rather than resolving a mutable tag again.
	var digests []string
	b, err = worker.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image)
	if err != nil || json.Unmarshal(b, &digests) != nil || len(digests) == 0 || !monitorImageRE.MatchString(digests[0]) || !strings.Contains(digests[0], "@sha256:") {
		return fail("Cannot pin the monitoring image to its pulled digest")
	}
	pinnedImage := digests[0]
	if err = a.Swarm.Network(ctx); err != nil {
		return fail("Cannot prepare the owned monitoring overlay network")
	}
	name := monitorServiceName(status.NodeID)
	exists, err := a.monitorServiceExists(ctx, status.NodeID)
	if err != nil {
		return fail(err.Error())
	}
	payload, _ := json.Marshal(config)
	// Send credentials on SSH stdin, never in argv or logs.
	_, err = worker.RunInput(ctx, payload, "sh", "-c", `set -eu; umask 077; mkdir -p /var/lib/rasul-monitor; chmod 700 /var/lib/rasul-monitor; cat > /var/lib/rasul-monitor/config.new; chmod 600 /var/lib/rasul-monitor/config.new; mv /var/lib/rasul-monitor/config.new /var/lib/rasul-monitor/config.json`)
	if err != nil {
		return fail("Cannot write private monitoring credentials. The SSH account needs permission to create /var/lib/rasul-monitor")
	}
	if exists {
		if _, err = a.Swarm.Runner.Run(ctx, "docker", "service", "rm", name); err != nil {
			return fail("Cannot replace the existing monitoring service")
		}
	}
	_, err = a.Swarm.Runner.Run(ctx, "docker", "service", "create", "--detach=true", "--name", name, "--label", "rasul.monitoring=true", "--label", "rasul.monitor.node="+status.NodeID, "--container-label", "rasul.monitoring=true", "--replicas", "1", "--constraint", "node.role==worker", "--constraint", "node.id=="+status.NodeID, "--user", "0", "--read-only", "--network", a.Swarm.Config.Network, "--cap-drop", "ALL", "--limit-memory", "256M", "--limit-cpu", "0.5", "--restart-condition", "any", "--restart-delay", "5s", "--with-registry-auth", "--mount", "type=bind,src=/proc,dst=/host/proc,readonly", "--mount", "type=bind,src=/,dst=/host/root,readonly,bind-propagation=rslave", "--mount", "type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock,readonly", "--mount", "type=bind,src=/var/lib/rasul-monitor/config.json,dst=/etc/rasul-monitor.json,readonly", "--entrypoint", "/data/bin/rasul", pinnedImage, "-mode", "agent", "-agent-config", "/etc/rasul-monitor.json")
	if err != nil {
		return fail("Monitoring service could not start. Check worker Docker logs and host mount support")
	}
	if err = m.installation(status.NodeID, "awaiting_report", ""); err != nil {
		return status.NodeID, fmt.Errorf("Agent started, but installation status could not be saved")
	}
	return status.NodeID, nil
}

func (a *API) monitorServiceExists(ctx context.Context, id string) (bool, error) {
	name := monitorServiceName(id)
	b, err := a.Swarm.Runner.Run(ctx, "docker", "service", "ls", "--filter", "name="+name, "--format", "{{.Name}}")
	if err != nil {
		return false, fmt.Errorf("Cannot inspect monitoring services")
	}
	exists := false
	for _, n := range strings.Fields(string(b)) {
		if n == name {
			exists = true
		}
	}
	if !exists {
		return false, nil
	}
	b, err = a.Swarm.Runner.Run(ctx, "docker", "service", "inspect", name)
	var services []struct {
		Spec struct {
			Name         string
			Labels       map[string]string
			TaskTemplate struct {
				Placement struct{ Constraints []string }
			}
		}
	}
	if err != nil || json.Unmarshal(b, &services) != nil || len(services) != 1 {
		return false, fmt.Errorf("Cannot verify monitoring service ownership")
	}
	s := services[0].Spec
	if s.Name != name || s.Labels["rasul.monitoring"] != "true" || s.Labels["rasul.monitor.node"] != id {
		return false, fmt.Errorf("Existing monitoring service is not owned by this Rasul worker")
	}
	constrained := false
	for _, c := range s.TaskTemplate.Placement.Constraints {
		if c == "node.id=="+id {
			constrained = true
		}
	}
	if !constrained {
		return false, fmt.Errorf("Monitoring service is not pinned to its worker")
	}
	return true, nil
}

func (a *API) installMonitoring(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	id := r.PathValue("node")
	if !nodeIDRE.MatchString(id) {
		http.Error(w, "Invalid worker ID", 400)
		return
	}
	var in connectionInput
	if decode(w, r, &in) != nil || in.Password == "" {
		http.Error(w, "Provide worker SSH credentials to install or retry monitoring", 400)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "A deployment or cluster update is running. Retry shortly.", 409)
		return
	}
	defer a.deployMu.Unlock()
	dir := filepath.Dir(a.Monitor.path)
	setup := &ManagerConnection{path: filepath.Join(dir, "monitor-install.json"), config: Config{KnownHosts: filepath.Join(dir, "worker-hosts")}}
	c, temp, err := setup.candidate(in)
	if err != nil {
		http.Error(w, "Invalid worker SSH settings", 400)
		return
	}
	defer os.RemoveAll(temp)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	_, err = a.provisionMonitoring(ctx, SSH{c}, id)
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	if b, err := os.ReadFile(c.KnownHosts); err == nil {
		_ = writeWorkerSettings(filepath.Join(dir, "worker-hosts"), b)
	}
	w.WriteHeader(204)
}

func (a *API) uninstallMonitoring(ctx context.Context, worker Runner, id string) error {
	exists, err := a.monitorServiceExists(ctx, id)
	if err != nil {
		return err
	}
	if exists {
		if _, err = a.Swarm.Runner.Run(ctx, "docker", "service", "rm", monitorServiceName(id)); err != nil {
			return fmt.Errorf("Cannot remove the monitoring service")
		}
	}
	if worker != nil {
		if err := removeSensor(ctx, worker, id); err != nil {
			return err
		}
		if _, err = worker.Run(ctx, "rm", "-f", "/var/lib/rasul-monitor/config.json", "/var/lib/rasul-monitor/config.new"); err != nil {
			return fmt.Errorf("Cannot remove private monitoring credentials")
		}
	}
	return nil
}
