package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var sensorInterfaceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,31}$`)

const defaultSensorRules = `alert tcp any any -> $HOME_NET any (msg:"Rasul high SYN connection rate"; flags:S; flow:stateless; detection_filter:track by_src,count 20,seconds 60; sid:1000001; rev:1;)
`

func sensorYAML(iface, network string) string {
	return fmt.Sprintf(`%%YAML 1.1
---
vars:
  address-groups:
    HOME_NET: "%s"
    EXTERNAL_NET: "any"
default-rule-path: /var/lib/suricata/rules
classification-file: /etc/suricata/classification.config
reference-config-file: /etc/suricata/reference.config
threshold-file: /etc/suricata/threshold.config
rule-files:
  - suricata.rules
  - local.rules
af-packet:
  - interface: %s
    threads: 1
    cluster-id: 99
    cluster-type: cluster_flow
    defrag: yes
outputs:
  - eve-log:
      enabled: yes
      filetype: regular
      filename: eve.json
      types:
        - alert
        - flow
        - stats:
            totals: yes
            threads: no
stats:
  enabled: yes
  interval: 30
unix-command:
  enabled: no
`, network, iface)
}
func sensorOwned(ctx context.Context, worker Runner, id string) (bool, error) {
	b, err := worker.Run(ctx, "docker", "ps", "-a", "--filter", "name=^/rasul-suricata$", "--format", "{{.Names}}")
	if err != nil {
		return false, fmt.Errorf("Cannot inspect existing Suricata sensor")
	}
	if strings.TrimSpace(string(b)) != "rasul-suricata" {
		return false, nil
	}
	b, err = worker.Run(ctx, "docker", "inspect", "--format", "{{json .Config.Labels}}", "rasul-suricata")
	var labels map[string]string
	if err != nil || json.Unmarshal(b, &labels) != nil || labels["rasul.suricata"] != "true" || labels["rasul.monitor.node"] != id {
		return false, fmt.Errorf("Existing rasul-suricata container is not owned by this worker")
	}
	return true, nil
}
func removeSensor(ctx context.Context, worker Runner, id string) error {
	exists, err := sensorOwned(ctx, worker, id)
	if err != nil {
		return err
	}
	if exists {
		if _, err = worker.Run(ctx, "docker", "rm", "-f", "rasul-suricata"); err != nil {
			return fmt.Errorf("Cannot stop Suricata sensor")
		}
	}
	return nil
}
func installSensor(ctx context.Context, worker inputRunner, id, image, iface, network, rules string) error {
	if !monitorImageRE.MatchString(image) || !sensorInterfaceRE.MatchString(iface) {
		return fmt.Errorf("Invalid sensor image or network interface")
	}
	if _, _, err := net.ParseCIDR(network); err != nil {
		return fmt.Errorf("HOME_NET must be one valid CIDR, such as 192.0.2.10/32")
	}
	if len(rules) > 65536 {
		return fmt.Errorf("Local rules exceed 64 KiB")
	}
	if strings.TrimSpace(rules) == "" {
		rules = defaultSensorRules
	}
	for _, line := range strings.Split(rules, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "alert ") {
			return fmt.Errorf("Only detection-only alert rules are permitted")
		}
	}
	exists, err := sensorOwned(ctx, worker, id)
	if err != nil {
		return err
	}
	if _, err = worker.Run(ctx, "docker", "pull", image); err != nil {
		return fmt.Errorf("Cannot pull Suricata image")
	}
	b, err := worker.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image)
	var digests []string
	if err != nil || json.Unmarshal(b, &digests) != nil || len(digests) == 0 || !monitorImageRE.MatchString(digests[0]) || !strings.Contains(digests[0], "@sha256:") {
		return fmt.Errorf("Cannot pin Suricata image to its registry digest")
	}
	pinned := digests[0]
	_, err = worker.RunInput(ctx, []byte(sensorYAML(iface, network)), "sh", "-c", `set -eu; umask 027; mkdir -p /var/lib/rasul-suricata/staging/data/rules /var/lib/rasul-suricata/data/rules /var/lib/rasul-suricata/log; cat > /var/lib/rasul-suricata/staging/suricata.yaml`)
	if err != nil {
		return fmt.Errorf("Cannot write Suricata staging configuration")
	}
	stage := []string{"--mount", "type=bind,src=/var/lib/rasul-suricata/staging/data,dst=/var/lib/suricata"}
	update := append([]string{"docker", "run", "--rm", "--user", "0", "--entrypoint", "suricata-update"}, stage...)
	update = append(update, pinned, "--no-test", "--no-reload")
	if _, err = worker.Run(ctx, update...); err != nil {
		return fmt.Errorf("Suricata rule update failed. Check outbound access to the rule feed; the current sensor was left running")
	}
	if _, err = worker.RunInput(ctx, []byte(rules), "sh", "-c", `umask 027; cat > /var/lib/rasul-suricata/staging/data/rules/local.rules`); err != nil {
		return fmt.Errorf("Cannot write local detection rules")
	}
	test := append([]string{"docker", "run", "--rm", "--network", "none", "--user", "0", "--entrypoint", "suricata"}, stage...)
	test = append(test, "--mount", "type=bind,src=/var/lib/rasul-suricata/staging/suricata.yaml,dst=/etc/rasul/suricata.yaml,readonly", pinned, "-T", "-c", "/etc/rasul/suricata.yaml")
	if _, err = worker.Run(ctx, test...); err != nil {
		return fmt.Errorf("Suricata configuration or rules failed validation. The current sensor was left running")
	}
	if exists {
		if err = removeSensor(ctx, worker, id); err != nil {
			return err
		}
	}
	_, err = worker.Run(ctx, "sh", "-c", `set -eu; cp -a /var/lib/rasul-suricata/staging/data/rules/. /var/lib/rasul-suricata/data/rules/; cp /var/lib/rasul-suricata/staging/suricata.yaml /var/lib/rasul-suricata/suricata.yaml; printf '#!/bin/sh\nlogrotate /etc/logrotate.d/suricata\n' > /var/lib/rasul-suricata/rotate; chmod 755 /var/lib/rasul-suricata/rotate`)
	if err != nil {
		return fmt.Errorf("Validated Suricata files could not be activated. Retry installation")
	}
	_, err = worker.Run(ctx, "docker", "run", "-d", "--name", "rasul-suricata", "--label", "rasul.suricata=true", "--label", "rasul.monitor.node="+id, "--restart", "unless-stopped", "--network", "host", "--cap-add", "NET_ADMIN", "--cap-add", "NET_RAW", "--cap-add", "SYS_NICE", "--memory", "1g", "--cpus", "1", "--pids-limit", "256", "--log-opt", "max-size=10m", "--log-opt", "max-file=3", "-e", "PUID=0", "-e", "PGID=0", "-e", "ENABLE_CRON=yes", "--mount", "type=bind,src=/var/lib/rasul-suricata/data,dst=/var/lib/suricata", "--mount", "type=bind,src=/var/lib/rasul-suricata/log,dst=/var/log/suricata", "--mount", "type=bind,src=/var/lib/rasul-suricata/suricata.yaml,dst=/etc/rasul/suricata.yaml,readonly", "--mount", "type=bind,src=/var/lib/rasul-suricata/rotate,dst=/etc/cron.hourly/rasul-rotate,readonly", pinned, "-c", "/etc/rasul/suricata.yaml", "-i", iface)
	if err != nil {
		return fmt.Errorf("Suricata sensor did not start. Check its Docker logs and capture interface")
	}
	return nil
}
func (a *API) securitySensor(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	id := r.PathValue("node")
	if !nodeIDRE.MatchString(id) {
		http.Error(w, "Invalid worker ID", 400)
		return
	}
	var input struct {
		connectionInput
		Action    string `json:"action"`
		Interface string `json:"interface"`
		Network   string `json:"network"`
		Rules     string `json:"rules"`
	}
	if decode(w, r, &input) != nil || input.Password == "" || (input.Action != "install" && input.Action != "remove") {
		http.Error(w, "Provide SSH credentials and choose install or remove", 400)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "Another cluster change is in progress", 409)
		return
	}
	defer a.deployMu.Unlock()
	dir := filepath.Dir(a.Monitor.path)
	setup := &ManagerConnection{path: filepath.Join(dir, "sensor-install.json"), config: Config{KnownHosts: filepath.Join(dir, "worker-hosts")}}
	c, temp, err := setup.candidate(input.connectionInput)
	if err != nil {
		http.Error(w, "Invalid SSH connection settings", 400)
		return
	}
	defer os.RemoveAll(temp)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	worker := SSH{c}
	b, err := worker.Run(ctx, "docker", "info", "--format", "{{json .Swarm}}")
	var state struct {
		NodeID           string
		ControlAvailable bool
		LocalNodeState   string
	}
	if err != nil || json.Unmarshal(b, &state) != nil || state.NodeID != id || state.ControlAvailable || state.LocalNodeState != "active" {
		http.Error(w, "SSH server is not the selected active worker", 409)
		return
	}
	m := a.Monitor
	m.mu.Lock()
	entry, registered := m.disk.Workers[id]
	image := m.security.Settings.SensorImage
	m.mu.Unlock()
	if !registered || entry.Status == "revoked" {
		http.Error(w, "Install monitoring on this worker before installing a sensor", 409)
		return
	}
	if input.Action == "remove" {
		err = removeSensor(ctx, worker, id)
	} else {
		err = installSensor(ctx, worker, id, image, input.Interface, input.Network, input.Rules)
	}
	record := sensorInstallation{Interface: input.Interface, Image: image, Rules: input.Rules, Updated: time.Now(), Status: "awaiting_events"}
	if input.Action == "remove" {
		record.Status = "disabled"
	}
	if err != nil {
		record.Status = "failed"
		record.Error = err.Error()
	}
	m.mu.Lock()
	m.security.Sensors[id] = record
	persist := m.saveSecurityLocked()
	m.mu.Unlock()
	if persist != nil {
		http.Error(w, "Sensor action completed, but its status could not be persisted", 500)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	if b, e := os.ReadFile(c.KnownHosts); e == nil {
		_ = writeWorkerSettings(filepath.Join(dir, "worker-hosts"), b)
	}
	w.WriteHeader(204)
}
