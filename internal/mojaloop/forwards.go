package mojaloop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type forwardTarget struct {
	id, namespace, service, ports string
}

var forwardTargets = []forwardTarget{
	{"toolkit", "kube-system", "traefik", "8080:80"},
	{"mcm", mcmNamespace, mcmLegacySvc, "8181:8080"},
	{"grafana", monitoringNamespace, grafanaService, "8300:80"},
}

type forwardStatus struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

type portForward struct {
	target forwardTarget
	status forwardStatus
	cancel context.CancelFunc
}

type forwardManager struct {
	ctx     context.Context
	run     func(context.Context, forwardTarget, func()) error
	mu      sync.Mutex
	wg      sync.WaitGroup
	closed  bool
	entries map[string]*portForward
	targets []forwardTarget
}

func newForwardManager(ctx context.Context, run func(context.Context, forwardTarget, func()) error) *forwardManager {
	return newScopedForwardManager(ctx, run, forwardTargets)
}

func newScopedForwardManager(ctx context.Context, run func(context.Context, forwardTarget, func()) error, targets []forwardTarget) *forwardManager {
	manager := &forwardManager{ctx: ctx, run: run, entries: make(map[string]*portForward, len(targets)), targets: targets}
	for _, target := range targets {
		manager.entries[target.id] = &portForward{target: target, status: forwardStatus{ID: target.id, State: "stopped"}}
	}
	return manager
}

func (m *forwardManager) statuses() []forwardStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]forwardStatus, 0, len(m.targets))
	for _, target := range m.targets {
		result = append(result, m.entries[target.id].status)
	}
	return result
}

func (m *forwardManager) set(id, action string) (forwardStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[id]
	if !ok || m.closed || m.ctx.Err() != nil {
		return forwardStatus{}, false
	}
	switch action {
	case "start":
		if entry.cancel == nil {
			ctx, cancel := context.WithCancel(m.ctx)
			entry.cancel = cancel
			entry.status.State = "starting"
			entry.status.Error = ""
			m.wg.Add(1)
			go m.runForward(ctx, entry)
		}
	case "stop":
		entry.status.Error = ""
		if entry.cancel != nil {
			entry.status.State = "stopping"
			entry.cancel()
		} else {
			entry.status.State = "stopped"
		}
	default:
		return forwardStatus{}, false
	}
	return entry.status, true
}

func (m *forwardManager) runForward(ctx context.Context, entry *portForward) {
	defer m.wg.Done()
	err := m.run(ctx, entry.target, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if entry.status.State == "starting" && ctx.Err() == nil {
			entry.status.State = "running"
		}
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		entry.status.State = "stopped"
	} else {
		entry.status.State = "failed"
		entry.status.Error = "The port-forward ended. Start it again to reconnect."
		if err != nil {
			entry.status.Error = err.Error()
		}
	}
	entry.cancel()
	entry.cancel = nil
}

func (m *forwardManager) close() {
	m.mu.Lock()
	m.closed = true
	for _, entry := range m.entries {
		if entry.cancel != nil {
			entry.cancel()
		}
	}
	m.mu.Unlock()
	m.wg.Wait()
}

func (c cluster) runPortForward(ctx context.Context, target forwardTarget, ready func()) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timeout := errors.New("timed out waiting for kubectl to listen")
	timer := time.AfterFunc(45*time.Second, func() { cancel(timeout) })
	defer timer.Stop()

	localPort, _, _ := strings.Cut(target.ports, ":")
	output := &forwardOutput{
		prefix: "Forwarding from 127.0.0.1:" + localPort + " -> ",
		ready: func() {
			if timer.Stop() {
				ready()
			}
		},
	}
	cmd := subprocess(ctx, "kubectl",
		"--kubeconfig", c.kubeconfig, "--context", c.context, "--namespace", target.namespace,
		"port-forward", "--address", "127.0.0.1", "--pod-running-timeout=30s",
		"svc/"+target.service, target.ports)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if errors.Is(context.Cause(ctx), timeout) {
		return timeout
	}
	if err != nil {
		if message := strings.TrimSpace(output.tail); message != "" {
			return fmt.Errorf("kubectl: %s", message)
		}
		return fmt.Errorf("kubectl: %w", err)
	}
	return nil
}

type forwardOutput struct {
	prefix string
	tail   string
	ready  func()
}

func (o *forwardOutput) Write(p []byte) (int, error) {
	o.tail += string(p)
	if o.ready != nil && strings.Contains(o.tail, o.prefix) {
		o.ready()
		o.ready = nil
	}
	if len(o.tail) > 1200 {
		o.tail = o.tail[len(o.tail)-1200:]
	}
	return len(p), nil
}

func (d *dashboard) activeForwards() *forwardManager {
	if d.currentRole() == roleDFSP {
		return d.dfspForwards
	}
	return d.forwards
}

func (d *dashboard) forwardStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.activeForwards().statuses())
}

func (d *dashboard) changeForward(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if decodeRequest(w, r, &req) {
		id := r.PathValue("id")
		forwards := d.activeForwards()
		if forwards == d.forwards && id == "toolkit" && req.Action == "stop" {
			if err := d.clearAutoForward(); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the browser forward stop preference"})
				return
			}
		}
		if status, ok := forwards.set(id, req.Action); ok {
			writeJSON(w, http.StatusOK, status)
			return
		}
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "choose a supported port-forward and action"})
}
