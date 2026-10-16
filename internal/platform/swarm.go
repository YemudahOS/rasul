package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

type Runner interface {
	Run(context.Context, ...string) ([]byte, error)
}
type SSH struct{ Config Config }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func (s SSH) Run(ctx context.Context, args ...string) ([]byte, error) {
	return s.run(ctx, nil, args...)
}
func (s SSH) RunInput(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	return s.run(ctx, input, args...)
}
func (s SSH) run(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	if strings.HasSuffix(s.Config.Manager, "@manager.example.com") {
		return nil, fmt.Errorf("Swarm manager is not configured: replace deploy@manager.example.com in /data/state/rasul.json and restart Rasul")
	}
	settings := []struct{ path, label string }{{s.Config.Identity, "SSH identity"}, {s.Config.KnownHosts, "verified known_hosts"}}
	if s.Config.SSHPasswordFile != "" {
		settings = []struct{ path, label string }{{s.Config.SSHPasswordFile, "SSH password"}, {s.Config.KnownHosts, "stored host identity"}}
	}
	for _, setting := range settings {
		f, err := os.Open(setting.path)
		if err != nil {
			return nil, fmt.Errorf("%s file is missing or unreadable at %s; mount it read-only and ensure the Rasul user can read it", setting.label, setting.path)
		}
		info, err := f.Stat()
		f.Close()
		if err != nil || !info.Mode().IsRegular() || (info.Size() == 0 && !(s.Config.SSHPasswordFile != "" && setting.path == s.Config.KnownHosts)) {
			return nil, fmt.Errorf("%s must be a nonempty regular file at %s", setting.label, setting.path)
		}
	}
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = quote(a)
	}
	port := s.Config.SSHPort
	if port == 0 {
		port = 22
	}
	c := exec.CommandContext(ctx, "ssh", "-T", "-p", fmt.Sprint(port), "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10", "-o", "IdentitiesOnly=yes", "-o", "UserKnownHostsFile="+s.Config.KnownHosts, "-i", s.Config.Identity, s.Config.Manager, strings.Join(q, " "))
	if s.Config.SSHPasswordFile != "" {
		c = exec.CommandContext(ctx, "sshpass", "-f", s.Config.SSHPasswordFile, "ssh", "-T", "-p", fmt.Sprint(port), "-o", "BatchMode=no", "-o", "NumberOfPasswordPrompts=1", "-o", "PreferredAuthentications=password,keyboard-interactive", "-o", "PubkeyAuthentication=no", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10", "-o", "UserKnownHostsFile="+s.Config.KnownHosts, s.Config.Manager, strings.Join(q, " "))
	}
	// Log streaming is unstructured; inventory and inspection commands require
	if input != nil {
		c.Stdin = bytes.NewReader(input)
	}
	// clean stdout because SSH can emit first-connection warnings on stderr.
	if len(args) >= 3 && args[0] == "docker" && args[1] == "service" && args[2] == "logs" {
		b, e := c.CombinedOutput()
		if e != nil {
			return nil, fmt.Errorf("SSH Docker command failed: %w: %.2048s", e, b)
		}
		return b, nil
	}
	return sshCommandOutput(c)
}

func sshCommandOutput(c *exec.Cmd) ([]byte, error) {
	b, e := c.Output()
	if e != nil {
		var exitErr *exec.ExitError
		var detail []byte
		if errors.As(e, &exitErr) {
			detail = exitErr.Stderr
		}
		return nil, fmt.Errorf("SSH Docker command failed: %w: %.2048s", e, detail)
	}
	return b, nil
}

type Swarm struct {
	Runner Runner
	Config Config
}

func (s Swarm) Network(ctx context.Context) error {
	b, e := s.Runner.Run(ctx, "docker", "network", "ls", "--filter", "name="+s.Config.Network, "--format", "{{.Name}}")
	if e != nil {
		return e
	}
	if !slices.Contains(strings.Fields(string(b)), s.Config.Network) {
		if _, e = s.Runner.Run(ctx, "docker", "network", "create", "--driver", "overlay", "--opt", "encrypted", "--label", "rasul.managed=true", s.Config.Network); e != nil {
			return e
		}
	}
	b, e = s.Runner.Run(ctx, "docker", "network", "inspect", s.Config.Network)
	if e != nil {
		return e
	}
	var n []struct {
		Driver, Scope string
		Labels        map[string]string
		Options       map[string]string
	}
	if json.Unmarshal(b, &n) != nil || len(n) != 1 || n[0].Driver != "overlay" || n[0].Scope != "swarm" || n[0].Labels["rasul.managed"] != "true" {
		return fmt.Errorf("network ownership or driver mismatch")
	}
	if _, ok := n[0].Options["encrypted"]; !ok {
		return fmt.Errorf("network encryption required")
	}
	return nil
}
func (s Swarm) Deploy(ctx context.Context, a App, t string) error {
	_, err := s.DeployRevision(ctx, a, t)
	return err
}
func (s Swarm) DeployRevision(ctx context.Context, a App, t string) (Release, error) {
	return s.deployRevision(ctx, a, t, "")
}
func (s Swarm) deployRevision(ctx context.Context, a App, t, resolvedDigest string) (Release, error) {
	if !allowed(a, t) {
		return Release{}, fmt.Errorf("tag not allowed")
	}
	if err := s.Worker(ctx, a); err != nil {
		return Release{}, err
	}
	revision := Release{Service: ServiceName(a, t)}
	image := a.Repository + ":" + t
	if channel(t) {
		if resolvedDigest == "" {
			var err error
			resolvedDigest, err = s.ResolveDigest(ctx, a.Repository, t)
			if err != nil {
				return Release{}, err
			}
		}
		if !digestRE.MatchString(resolvedDigest) {
			return Release{}, fmt.Errorf("invalid image digest")
		}
		revision.Digest = resolvedDigest
		image = a.Repository + "@" + revision.Digest
		revision.Service = RevisionServiceName(a, t, revision.Digest)
	}
	if e := s.Network(ctx); e != nil {
		return Release{}, e
	}
	n := revision.Service
	b, e := s.Runner.Run(ctx, "docker", "service", "ls", "--filter", "name="+n, "--format", "{{.Name}}")
	if e != nil {
		return Release{}, e
	}
	if !slices.Contains(strings.Fields(string(b)), n) {
		args := []string{"docker", "service", "create", "--detach=true", "--name", n, "--network", s.Config.Network, "--endpoint-mode", "vip", "--label", "rasul.managed=true", "--label", "rasul.app=" + a.Name, "--label", "rasul.version=" + t, "--replicas", fmt.Sprint(a.Replicas), "--limit-cpu", "1", "--limit-memory", "512M", "--restart-condition", "on-failure", "--restart-max-attempts", "5", "--with-registry-auth"}
		if a.NodeHostname != "" {
			if !nodeHostnameRE.MatchString(a.NodeHostname) {
				return Release{}, fmt.Errorf("invalid worker hostname")
			}
			args = append(args, "--constraint", "node.role==worker", "--constraint", "node.hostname=="+a.NodeHostname)
		}
		if revision.Digest != "" {
			args = append(args, "--label", "rasul.digest="+revision.Digest)
		}
		args = append(args, image)
		_, e = s.Runner.Run(ctx, args...)
		if e != nil {
			return Release{}, e
		}
	}
	if err := s.ReadyRevision(ctx, a, t, revision); err != nil {
		return Release{}, err
	}
	return revision, nil
}
func (s Swarm) ResolveDigest(ctx context.Context, repository, tag string) (string, error) {
	image := repository + ":" + tag
	if _, err := s.Runner.Run(ctx, "docker", "pull", image); err != nil {
		return "", err
	}
	b, err := s.Runner.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image)
	if err != nil {
		return "", err
	}
	var digests []string
	if json.Unmarshal(b, &digests) != nil {
		return "", fmt.Errorf("invalid registry digest response")
	}
	for _, ref := range digests {
		parts := strings.Split(ref, "@")
		if len(parts) == 2 && normalizeRepository(parts[0]) == normalizeRepository(repository) && digestRE.MatchString(parts[1]) {
			return parts[1], nil
		}
	}
	return "", fmt.Errorf("image has no verified registry digest")
}
func normalizeRepository(repository string) string {
	repository = strings.TrimPrefix(strings.TrimPrefix(repository, "docker.io/"), "index.docker.io/")
	if !strings.Contains(repository, "/") {
		repository = "library/" + repository
	}
	return repository
}

// Verify placement before creating any network or service.
func (s Swarm) Worker(ctx context.Context, a App) error {
	if a.NodeHostname == "" {
		return nil
	}
	if !nodeHostnameRE.MatchString(a.NodeHostname) {
		return fmt.Errorf("invalid worker hostname")
	}
	b, err := s.Runner.Run(ctx, "docker", "node", "inspect", a.NodeHostname)
	if err != nil {
		return err
	}
	var nodes []struct {
		Spec        struct{ Role, Availability string }
		Description struct{ Hostname string }
		Status      struct{ State string }
	}
	if json.Unmarshal(b, &nodes) != nil || len(nodes) != 1 {
		return fmt.Errorf("invalid worker inspection")
	}
	n := nodes[0]
	if n.Description.Hostname != a.NodeHostname || n.Spec.Role != "worker" || n.Spec.Availability != "active" || n.Status.State != "ready" {
		return fmt.Errorf("configured node %q must be an active, ready Swarm worker", a.NodeHostname)
	}
	return nil
}
func (s Swarm) Ready(ctx context.Context, a App, t string) error {
	return s.ReadyRevision(ctx, a, t, Release{Service: ServiceName(a, t)})
}
func (s Swarm) ReadyRevision(ctx context.Context, a App, t string, revision Release) error {
	if revision.Service != ServiceName(a, t) && !validRelease(a, t, revision) {
		return fmt.Errorf("invalid revision")
	}
	for {
		b, e := s.Runner.Run(ctx, "docker", "service", "inspect", revision.Service)
		if e != nil {
			return e
		}
		var v []struct {
			Spec struct {
				Mode         struct{ Replicated *struct{ Replicas uint64 } }
				Labels       map[string]string
				TaskTemplate struct {
					ContainerSpec struct{ Image string }
					Placement     struct{ Constraints []string }
				}
			}
		}
		if json.Unmarshal(b, &v) != nil || len(v) != 1 {
			return fmt.Errorf("invalid inspection")
		}
		x := v[0]
		im := x.Spec.TaskTemplate.ContainerSpec.Image
		imageMatches := im == a.Repository+":"+t || strings.HasPrefix(im, a.Repository+":"+t+"@sha256:")
		if revision.Digest != "" {
			imageMatches = im == a.Repository+"@"+revision.Digest && x.Spec.Labels["rasul.digest"] == revision.Digest
		}
		if x.Spec.Labels["rasul.managed"] != "true" || x.Spec.Labels["rasul.version"] != t || !imageMatches {
			return fmt.Errorf("service ownership or image mismatch")
		}
		if a.NodeHostname != "" {
			constraints := x.Spec.TaskTemplate.Placement.Constraints
			if !slices.Contains(constraints, "node.role==worker") || !slices.Contains(constraints, "node.hostname=="+a.NodeHostname) {
				return fmt.Errorf("service placement does not match configured worker; use a new release tag")
			}
		}
		if x.Spec.Mode.Replicated == nil || x.Spec.Mode.Replicated.Replicas != uint64(a.Replicas) {
			return fmt.Errorf("service replica configuration does not match application")
		}
		b, e = s.Runner.Run(ctx, "docker", "service", "ps", "--filter", "desired-state=running", "--no-trunc", "--format", "{{json .}}", revision.Service)
		if e != nil {
			return e
		}
		running, desired, e := taskCounts(b)
		if e != nil {
			return e
		}
		if desired == a.Replicas && running == a.Replicas {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func taskCounts(data []byte) (running, desired int, err error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var task struct{ DesiredState, CurrentState string }
		if json.Unmarshal([]byte(line), &task) != nil || task.DesiredState == "" || task.CurrentState == "" {
			return 0, 0, fmt.Errorf("invalid task status")
		}
		if task.DesiredState != "Running" {
			continue
		}
		desired++
		state := strings.Fields(task.CurrentState)
		if len(state) > 0 && state[0] == "Running" {
			running++
		}
	}
	return running, desired, nil
}
