package monitoring

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSocketInventoryAndSecurityParsing(t *testing.T) {
	data := []byte(" sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n 0: 00000000:0016 00000000:0000 0A 0 0 0 0 0 12345\n 1: 0100007F:1F90 0100007F:C350 01 0 0 0 0 0 54321\n")
	ports, connections, count := socketTable(data, "tcp")
	if len(ports) != 1 || ports[0].Port != 22 || ports[0].Address != "0.0.0.0" || count != 1 || len(connections) != 1 || connections[0].Local != "127.0.0.1:8080" {
		t.Fatal(ports, connections, count)
	}
	address, _, err := socketAddress("00000000000000000000000001000000:0016")
	if err != nil || address != "::1" {
		t.Fatal("IPv6 parsing", address, err)
	}
	now := time.Now().UTC()
	event, ok := parseSecurityLine("sshd: Failed password for root from 203.0.113.8 port 123 ssh2", "auth", now)
	if !ok || event.Kind != "ssh_failure" || event.Source != "203.0.113.8" {
		t.Fatal(event)
	}
	event, ok = parseSecurityLine("kernel: [UFW BLOCK] SRC=203.0.113.8 DST=192.0.2.1 DPT=8080", "kernel", now)
	if !ok || event.Port != 8080 {
		t.Fatal(event)
	}
	line := `{"timestamp":"2026-10-15T12:00:00Z","event_type":"alert","src_ip":"203.0.113.8","dest_ip":"192.0.2.1","dest_port":443,"flow_id":1234567890123456789,"alert":{"signature_id":1234,"signature":"Test rule","severity":1}}`
	eve, kind, ok := parseEVE(line)
	if !ok || kind != "alert" || eve.Signature != 1234 || eve.Flow != "1234567890123456789" {
		t.Fatal(eve)
	}
}
func TestSecurityLogCursorDoesNotDropPartialLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.log")
	prefix := "Oct 15 12:00:00 sshd: Failed password for root from 203.0.113.8 port 22 ssh2\n"
	if err := os.WriteFile(path, []byte(prefix+"partial"), 0600); err != nil {
		t.Fatal(err)
	}
	collector := securityCollector{}
	lines, err := collector.readLines(path)
	if err != nil || len(lines) != 1 {
		t.Fatal(lines, err)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	f.WriteString(" complete\n")
	f.Close()
	lines, err = collector.readLines(path)
	if err != nil || len(lines) != 1 || lines[0] != "partial complete" {
		t.Fatal("partial line lost", lines, err)
	}
	if err := os.WriteFile(path, []byte("rotated line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lines, err = collector.readLines(path)
	if err != nil || len(lines) != 1 || lines[0] != "rotated line" {
		t.Fatal("rotation not detected", lines, err)
	}
	root := t.TempDir()
	sample := (&securityCollector{root: root, proc: root}).collect(context.Background())
	if sample.Sources["tcp"] != "unavailable" || sample.Sensor.State != "not_installed" {
		t.Fatal("missing coverage reported as healthy", sample)
	}
}
