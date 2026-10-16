package monitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type dockerClient struct {
	client *http.Client
	base   string
}

func newDockerClient() *dockerClient {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}
	return &dockerClient{client: &http.Client{Transport: transport, Timeout: 4 * time.Second}, base: "http://docker"}
}
func (d *dockerClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", d.base+path, nil)
	if err != nil {
		return err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("Docker API returned HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}

type containerInspect struct {
	Name         string
	RestartCount int
	Config       struct {
		Image  string
		Labels map[string]string
	}
	State struct {
		Status, Error string
		ExitCode      int
		Health        *struct{ Status string }
	}
	HostConfig      struct{ NetworkMode string }
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string
		}
		Networks map[string]struct{ IPAddress string }
	}
}
type cpuUsage struct {
	TotalUsage  uint64   `json:"total_usage"`
	PercpuUsage []uint64 `json:"percpu_usage"`
}
type cpuStats struct {
	CPUUsage       cpuUsage `json:"cpu_usage"`
	SystemCPUUsage uint64   `json:"system_cpu_usage"`
	OnlineCPUs     uint64   `json:"online_cpus"`
}
type containerStats struct {
	CPUStats    cpuStats `json:"cpu_stats"`
	PreCPUStats cpuStats `json:"precpu_stats"`
	MemoryStats struct {
		Usage, Limit uint64
		Stats        map[string]uint64
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	}
	BlkioStats struct {
		IoServiceBytesRecursive []struct {
			Op    string
			Value uint64
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

func probeHTTP(ctx context.Context, client *http.Client, ip string, spec ServiceProbe) Probe {
	addr := net.ParseIP(ip)
	if addr == nil || (!addr.IsPrivate() && !addr.IsLoopback()) {
		return Probe{State: "unknown", Error: "No local container address is available"}
	}
	if spec.Port < 1 || spec.Port > 65535 || !strings.HasPrefix(spec.Path, "/") || strings.HasPrefix(spec.Path, "//") {
		return Probe{State: "not_configured"}
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(ip, fmt.Sprint(spec.Port)), Path: spec.Path}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return Probe{State: "unknown", Error: "Invalid probe configuration"}
	}
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return Probe{State: "not_responding", Error: "HTTP connection failed or timed out"}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	state := "responding"
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		state = "http_error"
	}
	return Probe{State: state, Status: res.StatusCode, Latency: float64(time.Since(start).Milliseconds())}
}
func (d *dockerClient) container(ctx context.Context, id string, specs map[string]ServiceProbe) (Container, error) {
	var inspect containerInspect
	if err := d.get(ctx, "/containers/"+id+"/json", &inspect); err != nil {
		return Container{}, err
	}
	c := Container{ID: id, Name: bounded(strings.TrimPrefix(inspect.Name, "/"), 512), Image: bounded(inspect.Config.Image, 2048), Service: inspect.Config.Labels["com.docker.swarm.service.name"], State: inspect.State.Status, Health: "not_configured", Restarts: inspect.RestartCount, ExitCode: inspect.State.ExitCode, Error: bounded(inspect.State.Error, 2048), Probe: Probe{State: "not_configured"}}
	if inspect.State.Health != nil {
		c.Health = inspect.State.Health.Status
	}
	for target, bindings := range inspect.NetworkSettings.Ports {
		for _, binding := range bindings {
			c.Ports = append(c.Ports, PublishedPort{Host: binding.HostIP, Port: binding.HostPort, Target: target})
		}
	}
	spec, hasProbe := specs[c.Service]
	if hasProbe {
		c.App, c.Tag = spec.App, spec.Tag
	}
	if c.State != "running" {
		if hasProbe {
			c.Probe.State = "not_running"
		}
		return c, nil
	}
	var stats containerStats
	if err := d.get(ctx, "/containers/"+id+"/stats?stream=false", &stats); err != nil {
		c.Error = "Container resource statistics unavailable"
	} else {
		current, previous := stats.CPUStats.CPUUsage.TotalUsage, stats.PreCPUStats.CPUUsage.TotalUsage
		system, prevSystem := stats.CPUStats.SystemCPUUsage, stats.PreCPUStats.SystemCPUUsage
		cpus := stats.CPUStats.OnlineCPUs
		if cpus == 0 {
			cpus = uint64(len(stats.CPUStats.CPUUsage.PercpuUsage))
		}
		if system > prevSystem && current >= previous && prevSystem > 0 && cpus > 0 {
			v := float64(current-previous) / float64(system-prevSystem) * float64(cpus) * 100
			c.CPU = &v
		}
		c.Memory = stats.MemoryStats.Usage
		c.MemoryLimit = stats.MemoryStats.Limit
		cache := stats.MemoryStats.Stats["inactive_file"]
		if cache == 0 {
			cache = stats.MemoryStats.Stats["total_inactive_file"]
		}
		if cache <= c.Memory {
			c.Memory -= cache
		}
		for _, n := range stats.Networks {
			c.RX += n.RxBytes
			c.TX += n.TxBytes
		}
		for _, io := range stats.BlkioStats.IoServiceBytesRecursive {
			switch strings.ToLower(io.Op) {
			case "read":
				c.ReadBytes += io.Value
			case "write":
				c.WriteBytes += io.Value
			}
		}
	}
	if hasProbe && spec.Path != "" {
		ip := ""
		if inspect.HostConfig.NetworkMode == "host" {
			ip = "127.0.0.1"
		} else {
			for _, network := range inspect.NetworkSettings.Networks {
				if network.IPAddress != "" {
					ip = network.IPAddress
					break
				}
			}
		}
		client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		c.Probe = probeHTTP(ctx, client, ip, spec)
	}
	return c, nil
}
func (d *dockerClient) containers(ctx context.Context, specs []ServiceProbe) ([]Container, []string) {
	var list []struct{ ID string }
	if err := d.get(ctx, "/containers/json?all=true", &list); err != nil {
		return []Container{}, []string{"Container inventory unavailable: " + err.Error()}
	}
	var errors []string
	if len(list) > 256 {
		list = list[:256]
		errors = append(errors, "Container inventory limited to 256 containers")
	}
	services := map[string]ServiceProbe{}
	for _, spec := range specs {
		services[spec.Service] = spec
	}
	results := make([]Container, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for index, item := range list {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				errors = append(errors, "Container collection deadline exceeded")
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			c, err := d.container(ctx, id, services)
			if err != nil {
				mu.Lock()
				errors = append(errors, "A container disappeared or could not be inspected")
				mu.Unlock()
				return
			}
			results[i] = c
		}(index, item.ID)
	}
	wg.Wait()
	out := make([]Container, 0, len(results))
	for _, c := range results {
		if c.ID != "" {
			out = append(out, c)
		}
	}
	if len(errors) > 8 {
		errors = errors[:8]
	}
	return out, errors
}

func ValidEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}
func bounded(value string, size int) string {
	if len(value) > size {
		return value[:size]
	}
	return value
}
func RunAgent(ctx context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var config AgentConfig
	if err = json.Unmarshal(b, &config); err != nil {
		return err
	}
	if !ValidEndpoint(config.Endpoint) || len(config.Token) < 32 || !regexp.MustCompile(`^[a-zA-Z0-9-]{1,64}$`).MatchString(config.NodeID) {
		return fmt.Errorf("invalid monitoring agent configuration")
	}
	docker := newDockerClient()
	var version struct{ APIVersion string }
	if err = docker.get(ctx, "/version", &version); err != nil {
		return err
	}
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+$`).MatchString(version.APIVersion) {
		return fmt.Errorf("invalid Docker API version")
	}
	docker.base += "/v" + version.APIVersion
	host := hostCollector{proc: "/host/proc", root: "/host/root"}
	security := securityCollector{proc: "/host/proc", root: "/host/root"}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var services []ServiceProbe
	var pendingLogs []LogResult
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	for {
		sampleCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		report := Report{NodeID: config.NodeID, Time: time.Now().UTC(), Containers: []Container{}, Errors: []string{}}
		report.Logs = pendingLogs
		var info struct{ Swarm struct{ NodeID string } }
		if err := docker.get(sampleCtx, "/info", &info); err != nil || info.Swarm.NodeID != config.NodeID {
			cancel()
			return fmt.Errorf("agent worker identity changed or Docker is unavailable")
		}
		report.Host, err = host.collect()
		if err != nil {
			report.Errors = append(report.Errors, "Host collection incomplete: "+err.Error())
		}
		if len(report.Host.Filesystems) > 128 {
			report.Host.Filesystems = report.Host.Filesystems[:128]
			report.Errors = append(report.Errors, "Filesystem inventory truncated")
		}
		if len(report.Host.Networks) > 128 {
			report.Host.Networks = report.Host.Networks[:128]
			report.Errors = append(report.Errors, "Network inventory truncated")
		}
		if len(report.Host.Disks) > 256 {
			report.Host.Disks = report.Host.Disks[:256]
			report.Errors = append(report.Errors, "Disk inventory truncated")
		}
		var containerErrors []string
		report.Containers, containerErrors = docker.containers(sampleCtx, services)
		report.Errors = append(report.Errors, containerErrors...)
		securitySample := security.collect(sampleCtx)
		for _, container := range report.Containers {
			if container.Name == "rasul-suricata" {
				securitySample.Sensor.State = container.State
				if container.State == "running" && (securitySample.Sensor.LastEvent.IsZero() || time.Since(securitySample.Sensor.LastEvent) > 2*time.Minute) {
					securitySample.Sensor.State = "awaiting_events"
				}
			}
		}
		report.Security = &securitySample
		cancel()
		payload, _ := json.Marshal(report)
		req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(config.Endpoint, "/")+"/api/v1/monitoring/reports", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+config.Token)
		req.Header.Set("Content-Type", "application/json")
		res, sendErr := client.Do(req)
		if sendErr != nil {
			log.Println("Monitoring report could not be delivered; retrying")
		} else {
			if res.StatusCode == 200 {
				pendingLogs = nil
				var reply Reply
				if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply) == nil {
					services = reply.Services
					ids := map[string]bool{}
					for _, c := range report.Containers {
						ids[c.ID] = true
					}
					for i, request := range reply.Logs {
						if i >= 2 {
							break
						}
						result := LogResult{ID: request.ID}
						if !ids[request.Container] {
							result.Error = "Container is not present in the current inventory"
						} else {
							text, err := docker.logs(ctx, request.Container)
							result.Text = text
							if err != nil {
								result.Error = "Cannot read container logs with this logging driver"
							}
						}
						pendingLogs = append(pendingLogs, result)
					}
				}
			} else {
				log.Printf("Monitoring report rejected: HTTP %d", res.StatusCode)
			}
			res.Body.Close()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
