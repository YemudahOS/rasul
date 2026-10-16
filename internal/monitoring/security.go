package monitoring

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Port struct {
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Process  string `json:"process"`
	PID      string `json:"pid"`
	Inode    string `json:"inode,omitempty"`
}
type Connection struct {
	Protocol string `json:"protocol"`
	Local    string `json:"local"`
	Remote   string `json:"remote"`
	State    string `json:"state"`
}
type SecurityEvent struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"time"`
	Kind        string    `json:"kind"`
	Source      string    `json:"source"`
	Port        int       `json:"port,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Message     string    `json:"message"`
	Signature   int       `json:"signature,omitempty"`
	Severity    int       `json:"severity,omitempty"`
	Flow        string    `json:"flow,omitempty"`
}
type Sensor struct {
	State     string    `json:"state"`
	LastEvent time.Time `json:"last_event"`
	Version   string    `json:"version,omitempty"`
	Error     string    `json:"error,omitempty"`
}
type SecuritySample struct {
	Ports           []Port            `json:"ports"`
	Connections     []Connection      `json:"connections"`
	ConnectionCount int               `json:"connection_count"`
	Events          []SecurityEvent   `json:"events"`
	Sources         map[string]string `json:"sources"`
	Sensor          Sensor            `json:"sensor"`
}
type PublishedPort struct {
	Host   string `json:"host"`
	Port   string `json:"port"`
	Target string `json:"target"`
}
type fileCursor struct {
	Offset int64
	Prefix string
}
type securityCollector struct {
	root, proc string
	files      map[string]fileCursor
	last       time.Time
	sensorLast time.Time
}

func socketAddress(value string) (string, int, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 2 {
		return "", 0, fmt.Errorf("invalid socket")
	}
	b, err := hex.DecodeString(parts[0])
	if err != nil {
		return "", 0, err
	}
	if len(b) != 4 && len(b) != 16 {
		return "", 0, fmt.Errorf("invalid address")
	}
	for offset := 0; offset < len(b); offset += 4 {
		binary.BigEndian.PutUint32(b[offset:], binary.LittleEndian.Uint32(b[offset:offset+4]))
	}
	port, err := strconv.ParseUint(parts[1], 16, 16)
	return net.IP(b).String(), int(port), err
}
func socketTable(data []byte, protocol string) ([]Port, []Connection, int) {
	ports := []Port{}
	connections := []Connection{}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		ip, port, err := socketAddress(f[1])
		if err != nil {
			continue
		}
		remote, rp, err := socketAddress(f[2])
		if err != nil {
			continue
		}
		listen := f[3] == "0A" || (strings.HasPrefix(protocol, "udp") && rp == 0)
		if listen {
			if len(ports) < 1024 {
				ports = append(ports, Port{Protocol: protocol, Address: ip, Port: port, Inode: f[9]})
			}
			continue
		}
		count++
		if len(connections) < 512 {
			states := map[string]string{"01": "established", "02": "syn_sent", "03": "syn_received", "04": "fin_wait_1", "05": "fin_wait_2", "06": "time_wait", "07": "closed", "08": "close_wait", "09": "last_ack", "0B": "closing"}
			connections = append(connections, Connection{Protocol: protocol, Local: net.JoinHostPort(ip, fmt.Sprint(port)), Remote: net.JoinHostPort(remote, fmt.Sprint(rp)), State: states[f[3]]})
		}
	}
	return ports, connections, count
}
func (c *securityCollector) readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	prefix := make([]byte, 64)
	n, _ := f.ReadAt(prefix, 0)
	sum := sha256.Sum256(prefix[:n])
	fingerprint := hex.EncodeToString(sum[:])
	if c.files == nil {
		c.files = map[string]fileCursor{}
	}
	previous, known := c.files[path]
	// Start near the tail on first collection, and handle truncation/rotation.
	offset := previous.Offset
	if !known || offset > st.Size() || (previous.Prefix != "" && previous.Prefix != fingerprint) {
		offset = st.Size() - 128*1024
		if offset < 0 {
			offset = 0
		}
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(io.LimitReader(f, 256*1024))
	if offset > 0 && (!known || previous.Offset != offset) {
		skipped, _ := reader.ReadString('\n')
		offset += int64(len(skipped))
	}
	lines := []string{}
	consumed := offset
	for len(lines) < 200 {
		line, err := reader.ReadString('\n')
		if err != nil {
			if len(line) > 65536 {
				consumed += int64(len(line))
			}
			break
		}
		consumed += int64(len(line))
		if len(line) <= 65536 {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	c.files[path] = fileCursor{Offset: consumed, Prefix: fingerprint}
	return lines, nil
}

var sourcePattern = regexp.MustCompile(`(?:from |SRC=)([0-9a-fA-F:.]+)`)
var portPattern = regexp.MustCompile(`DPT=([0-9]+)`)

func parseSecurityLine(line, origin string, now time.Time) (SecurityEvent, bool) {
	lower := strings.ToLower(line)
	event := SecurityEvent{Time: now, Kind: "", Message: ""}
	switch {
	case strings.Contains(lower, "failed password") || strings.Contains(lower, "invalid user") || strings.Contains(lower, "authentication failure"):
		event.Kind = "ssh_failure"
		event.Message = "SSH authentication failure"
	case strings.Contains(lower, "accepted password") || strings.Contains(lower, "accepted publickey"):
		event.Kind = "ssh_login"
		event.Message = "Successful SSH login"
	case strings.Contains(line, "SRC=") && (strings.Contains(lower, "block") || strings.Contains(lower, "drop") || strings.Contains(lower, "reject")):
		event.Kind = "firewall_block"
		event.Message = "Firewall rejected a connection"
		if match := portPattern.FindStringSubmatch(line); len(match) == 2 {
			event.Port, _ = strconv.Atoi(match[1])
		}
	case origin == "docker" && (strings.Contains(lower, "error") || strings.Contains(lower, "failed") || strings.Contains(lower, "oom")):
		event.Kind = "docker_error"
		event.Message = bounded(line, 512)
	default:
		return event, false
	}
	if match := sourcePattern.FindStringSubmatch(line); len(match) == 2 && net.ParseIP(match[1]) != nil {
		event.Source = match[1]
	}
	if len(line) >= 15 {
		if stamp, err := time.ParseInLocation("Jan _2 15:04:05", line[:15], time.UTC); err == nil {
			event.Time = time.Date(now.Year(), stamp.Month(), stamp.Day(), stamp.Hour(), stamp.Minute(), stamp.Second(), 0, time.UTC)
			if event.Time.After(now.Add(24 * time.Hour)) {
				event.Time = event.Time.AddDate(-1, 0, 0)
			}
		}
	}
	if first := strings.Fields(line); len(first) > 0 {
		if stamp, err := time.Parse(time.RFC3339, first[0]); err == nil {
			event.Time = stamp
		}
	}
	if event.Time.Before(now.Add(-5*time.Minute)) || event.Time.After(now.Add(5*time.Minute)) {
		return event, false
	}
	sum := sha256.Sum256([]byte(origin + "|" + line))
	event.ID = hex.EncodeToString(sum[:])
	return event, true
}
func parseEVE(line string) (SecurityEvent, string, bool) {
	var raw struct {
		Timestamp   string      `json:"timestamp"`
		EventType   string      `json:"event_type"`
		Source      string      `json:"src_ip"`
		Destination string      `json:"dest_ip"`
		Port        int         `json:"dest_port"`
		Flow        json.Number `json:"flow_id"`
		Alert       struct {
			Signature string `json:"signature"`
			ID        int    `json:"signature_id"`
			Severity  int    `json:"severity"`
		}
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return SecurityEvent{}, "", false
	}
	if raw.EventType != "alert" && raw.EventType != "flow" && raw.EventType != "stats" {
		return SecurityEvent{}, raw.EventType, false
	}
	timestamp, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
	event := SecurityEvent{Time: timestamp, Kind: "suricata_" + raw.EventType, Source: raw.Source, Destination: raw.Destination, Port: raw.Port, Signature: raw.Alert.ID, Severity: raw.Alert.Severity, Message: bounded(raw.Alert.Signature, 512), Flow: string(raw.Flow)}
	sum := sha256.Sum256([]byte(line))
	event.ID = hex.EncodeToString(sum[:])
	return event, raw.EventType, true
}
func (c *securityCollector) collect(ctx context.Context) SecuritySample {
	now := time.Now().UTC()
	sample := SecuritySample{Ports: []Port{}, Connections: []Connection{}, Events: []SecurityEvent{}, Sources: map[string]string{}, Sensor: Sensor{State: "not_installed"}}
	for _, proto := range []string{"tcp", "tcp6", "udp", "udp6"} {
		b, err := os.ReadFile(filepath.Join(c.proc, "1/net", proto))
		if err != nil {
			sample.Sources[proto] = "unavailable"
			continue
		}
		ports, connections, count := socketTable(b, proto)
		sample.Ports = append(sample.Ports, ports...)
		sample.Connections = append(sample.Connections, connections...)
		sample.ConnectionCount += count
		sample.Sources[proto] = "available"
	}
	if len(sample.Ports) > 1024 {
		sample.Ports = sample.Ports[:1024]
	}
	if len(sample.Connections) > 512 {
		sample.Connections = sample.Connections[:512]
	}
	owners := map[string][]int{}
	for i, p := range sample.Ports {
		owners[p.Inode] = append(owners[p.Inode], i)
	}
	processes, _ := os.ReadDir(c.proc)
	for i, process := range processes {
		if i > 8192 || ctx.Err() != nil {
			break
		}
		if _, err := strconv.Atoi(process.Name()); err != nil {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(c.proc, process.Name(), "fd"))
		if err != nil {
			continue
		}
		name, _ := os.ReadFile(filepath.Join(c.proc, process.Name(), "comm"))
		for j, fd := range fds {
			if j > 4096 {
				break
			}
			target, _ := os.Readlink(filepath.Join(c.proc, process.Name(), "fd", fd.Name()))
			if !strings.HasPrefix(target, "socket:[") {
				continue
			}
			inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
			for _, index := range owners[inode] {
				sample.Ports[index].Process = bounded(strings.TrimSpace(string(name)), 128)
				sample.Ports[index].PID = process.Name()
			}
		}
	}
	for _, file := range []string{"var/log/auth.log", "var/log/secure", "var/log/kern.log", "var/log/messages"} {
		path := filepath.Join(c.root, file)
		lines, err := c.readLines(path)
		if err != nil {
			sample.Sources[file] = "unavailable"
			continue
		}
		sample.Sources[file] = "available"
		for _, line := range lines {
			if event, ok := parseSecurityLine(line, file, now); ok {
				sample.Events = append(sample.Events, event)
			}
		}
	}
	// Journal access also supports distributions without text authentication logs.
	since := now.Add(-time.Minute)
	if !c.last.IsZero() {
		since = c.last.Add(-time.Second)
	}
	for _, dir := range []string{"var/log/journal", "run/log/journal"} {
		path := filepath.Join(c.root, dir)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		journalCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		b, err := exec.CommandContext(journalCtx, "journalctl", "--directory="+path, "--since="+since.Format(time.RFC3339), "--no-pager", "--output=json", "--lines=200", "SYSLOG_IDENTIFIER=sshd", "+", "_SYSTEMD_UNIT=docker.service", "+", "_TRANSPORT=kernel").Output()
		cancel()
		if err != nil {
			sample.Sources[dir] = "unavailable"
			continue
		}
		sample.Sources[dir] = "available"
		for _, line := range strings.Split(string(b), "\n") {
			var entry struct {
				Message    string `json:"MESSAGE"`
				Identifier string `json:"SYSLOG_IDENTIFIER"`
				Cursor     string `json:"__CURSOR"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil {
				continue
			}
			if event, ok := parseSecurityLine(entry.Message, entry.Identifier, now); ok {
				if entry.Cursor != "" {
					sum := sha256.Sum256([]byte(entry.Cursor))
					event.ID = hex.EncodeToString(sum[:])
				}
				sample.Events = append(sample.Events, event)
			}
		}
	}
	eve := filepath.Join(c.root, "var/lib/rasul-suricata/log/eve.json")
	if lines, err := c.readLines(eve); err == nil {
		sample.Sensor.State = "not_running"
		for _, line := range lines {
			event, kind, ok := parseEVE(line)
			if !ok {
				continue
			}
			if event.Time.After(c.sensorLast) {
				c.sensorLast = event.Time
			}
			if kind != "stats" && event.Time.After(now.Add(-5*time.Minute)) {
				sample.Events = append(sample.Events, event)
			}
		}
	}
	sample.Sensor.LastEvent = c.sensorLast
	if len(sample.Events) > 200 {
		sample.Events = sample.Events[len(sample.Events)-200:]
		sample.Sources["event_limit"] = "truncated to 200 events"
	}
	c.last = now
	return sample
}
