package monitoring

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostCollectorReadsHostMetricsAndCounterResets(t *testing.T) {
	proc := t.TempDir()
	files := map[string]string{
		"stat":    "cpu 200 0 300 400 100 0 0 0 0 0\ncpu0 200 0 300 400 100 0 0 0\n",
		"meminfo": "MemTotal: 1000 kB\nMemAvailable: 600 kB\nSwapTotal: 200 kB\nSwapFree: 100 kB\n",
		"uptime":  "3600.0 3000.0\n", "loadavg": "0.20 0.10 0.05 1/10 100\n",
		"1/net/dev": "eth0: 1000 0 0 0 0 0 0 0 3000 0 0 0 0 0 0 0\nlo: 1000 0 0 0 0 0 0 0 3000 0 0 0 0 0 0 0\nveth123: 1000 0 0 0 0 0 0 0 3000 0 0 0 0 0 0 0\n",
		"diskstats": "8 0 sda 1 0 4 0 1 0 8 0 0 0 0\n",
		"1/mounts":  "/dev/sda / ext4 rw 0 0\nproc /proc proc rw 0 0\n/dev/sda /var/lib/docker/overlay2/test ext4 rw 0 0\n",
	}
	for name, content := range files {
		path := filepath.Join(proc, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := hostCollector{proc: proc, root: "/host/root", previous: time.Now().Add(-15 * time.Second), cpu: 800, idle: 400, net: map[string][2]uint64{"eth0": {500, 1000}}, disks: map[string][2]uint64{"sda": {512, 1024}}, filesystem: func(string) (filesystemStats, error) {
		return filesystemStats{Total: 1024, Used: 512, Available: 512, Inodes: 100, InodesFree: 50}, nil
	}}
	host, err := c.collect()
	if err != nil {
		t.Fatal(err)
	}
	if host.CPU == nil || *host.CPU != 50 || host.MemoryUsed != 400*1024 || host.SwapUsed != 100*1024 || host.Uptime != 3600 || host.CPUs != 1 {
		t.Fatal("incorrect host metrics", host)
	}
	if len(host.Networks) != 1 || host.Networks[0].RXRate <= 0 || host.Disks[0].ReadRate <= 0 || len(host.Filesystems) != 1 {
		t.Fatal("host interface/filesystem isolation failed", host)
	}
	if rate(1, 10, 15) != 0 {
		t.Fatal("counter reset caused negative rate")
	}
	c.previous = time.Time{}
	host, err = c.collect()
	if err != nil || host.CPU != nil {
		t.Fatal("initial CPU sample was presented as measured usage")
	}
}

func TestDockerMetricsHealthAndProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("agent attempted a Docker mutation")
		}
		switch r.URL.Path {
		case "/containers/test/json":
			fmt.Fprint(w, `{"Name":"/orders.1","RestartCount":2,"Config":{"Image":"team/orders","Labels":{"com.docker.swarm.service.name":"orders-service"}},"State":{"Status":"running","Health":{"Status":"healthy"}},"NetworkSettings":{"Networks":{"rasul":{"IPAddress":"10.0.0.5"}}}}`)
		case "/containers/test/stats":
			fmt.Fprint(w, `{"cpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":1000,"online_cpus":4},"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":600},"memory_stats":{"usage":1000,"limit":2000,"stats":{"inactive_file":300}},"networks":{"eth0":{"rx_bytes":123,"tx_bytes":456}},"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":999}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := dockerClient{client: server.Client(), base: server.URL}
	container, err := d.container(context.Background(), "test", map[string]ServiceProbe{})
	if err != nil {
		t.Fatal(err)
	}
	if container.CPU == nil || *container.CPU != 100 || container.Memory != 700 || container.RX != 123 || container.TX != 456 || container.ReadBytes != 999 || container.Health != "healthy" || container.Restarts != 2 {
		t.Fatal("Docker statistics were not decoded", container)
	}
	probe := probeHTTP(context.Background(), &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
	})}, "10.0.0.5", ServiceProbe{Port: 8080, Path: "/health"})
	if probe.State != "http_error" || probe.Status != 503 {
		t.Fatal("HTTP errors reported healthy", probe)
	}
	probe = probeHTTP(context.Background(), server.Client(), "169.254.169.254", ServiceProbe{Port: 80, Path: "/"})
	if probe.State != "unknown" {
		t.Fatal("probe allowed a link-local metadata target")
	}
	for _, endpoint := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/path", "https://example.com?token=x"} {
		if ValidEndpoint(endpoint) {
			t.Fatal("unsafe reporting endpoint", endpoint)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestContainerLogFrameDecoding(t *testing.T) {
	var stream bytes.Buffer
	for _, line := range []string{"stdout line\n", "stderr line\n"} {
		var header [8]byte
		header[0] = 1
		binary.BigEndian.PutUint32(header[4:], uint32(len(line)))
		stream.Write(header[:])
		stream.WriteString(line)
	}
	text, err := readLogFrames(&stream)
	if err != nil || text != "stdout line\nstderr line\n" {
		t.Fatal(text, err)
	}
	var header [8]byte
	header[0] = 1
	binary.BigEndian.PutUint32(header[4:], 2<<20)
	if _, err := readLogFrames(bytes.NewReader(header[:])); err == nil {
		t.Fatal("unbounded log frame accepted")
	}
	if strings.Contains(text, string([]byte{0, 0, 0})) {
		t.Fatal("Docker multiplex framing leaked into logs")
	}
}
