package platform

import (
	"com.rasul/internal/monitoring"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func securityEvent(n int, kind string, port int) monitoring.SecurityEvent {
	sum := sha256.Sum256([]byte(fmt.Sprint(n, kind, port)))
	return monitoring.SecurityEvent{ID: hex.EncodeToString(sum[:]), Time: time.Now(), Kind: kind, Source: "203.0.113.8", Port: port, Message: "test evidence"}
}
func TestSecurityCorrelationDeduplicationAndSuppression(t *testing.T) {
	a, config := monitoringAPI(t)
	m := a.Monitor
	report := validMonitorReport(config.NodeID)
	report.Security = &monitoring.SecuritySample{Ports: []monitoring.Port{{Protocol: "tcp", Address: "0.0.0.0", Port: 22}}, Sources: map[string]string{}}
	for i := 0; i < 8; i++ {
		report.Security.Events = append(report.Security.Events, securityEvent(i, "ssh_failure", 0))
	}
	for i := 0; i < 12; i++ {
		report.Security.Events = append(report.Security.Events, securityEvent(i, "firewall_block", 1000+i))
	}
	if err := m.ingestSecurity(report, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, alert := range m.security.Alerts {
		kinds[alert.Kind] = true
	}
	if !kinds["suspected_scan"] || !kinds["suspected_brute_force"] {
		t.Fatal("correlation missed evidence", kinds)
	}
	previous := report
	copySample := *report.Security
	copySample.Ports = append([]monitoring.Port{}, report.Security.Ports...)
	copySample.Ports = append(copySample.Ports, monitoring.Port{Protocol: "tcp", Address: "0.0.0.0", Port: 8080})
	report.Security = &copySample
	if err := m.ingestSecurity(report, &previous, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(m.security.Events) != 20 {
		t.Fatal("event replay duplicated history", len(m.security.Events))
	}
	portAlert := false
	for _, alert := range m.security.Alerts {
		if strings.HasPrefix(alert.Kind, "new_port_") {
			portAlert = true
		}
	}
	if !portAlert {
		t.Fatal("new listener not detected")
	}
	m.security.Settings.Allowlist = []string{"203.0.113.0/24"}
	m.securityTick(context.Background(), &http.Client{})
	for _, alert := range m.security.Alerts {
		if alert.Source != "" && !alert.Suppressed {
			t.Fatal("allowlist did not suppress notification")
		}
	}
	m.security.Settings.Signatures = []int{123}
	report.Security.Events = []monitoring.SecurityEvent{securityEvent(123, "suricata_alert", 443)}
	report.Security.Events[0].Signature = 123
	if err := m.ingestSecurity(report, &previous, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, alert := range m.security.Alerts {
		if alert.Kind == "suricata_123" {
			t.Fatal("ignored signature raised alert")
		}
	}
	restored, err := openMonitor(m.path, "", "")
	if err != nil || len(restored.security.Events) != 21 {
		t.Fatal("security history not persisted", err)
	}
	if w := monitorCall(a, "GET", "/api/v1/security", "wrong", nil); w.Code != 401 {
		t.Fatal("security data exposed", w.Code)
	}
}

type securityTransport func(*http.Request) (*http.Response, error)

func (f securityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSecurityWebhookRetryAndSecretFiltering(t *testing.T) {
	a, _ := monitoringAPI(t)
	m := a.Monitor
	m.security.Settings.Webhook = "https://receiver.example.com/private-token"
	m.raise("node-1", "test_condition", "", "high", "test notification", time.Now())
	calls := 0
	client := &http.Client{Transport: securityTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	m.securityTick(context.Background(), client)
	for id, alert := range m.security.Alerts {
		if alert.Attempts != 1 || alert.Delivered {
			t.Fatal("failed delivery not recorded", alert)
		}
		alert.Next = time.Now().Add(-time.Second)
		m.security.Alerts[id] = alert
	}
	client.Transport = securityTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	m.securityTick(context.Background(), client)
	if calls != 2 {
		t.Fatal("retry did not run")
	}
	for _, alert := range m.security.Alerts {
		if !alert.Delivered {
			t.Fatal("delivery not recorded")
		}
	}
	w := monitorCall(a, "GET", "/api/v1/security", a.Token, nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-token") {
		t.Fatal("webhook secret exposed", w.Code, w.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://127.0.0.1/private", nil)
	if _, err := publicWebhookClient().Do(req); err == nil {
		t.Fatal("private webhook target allowed")
	}
}

type sensorRunner struct {
	calls   [][]string
	inputs  [][]byte
	invalid bool
}

func (s *sensorRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	s.calls = append(s.calls, args)
	cmd := strings.Join(args, " ")
	switch {
	case strings.Contains(cmd, "docker ps"):
		return nil, nil
	case strings.Contains(cmd, "image inspect"):
		return []byte(`["jasonish/suricata@sha256:` + strings.Repeat("a", 64) + `"]`), nil
	case strings.Contains(cmd, " -T ") && s.invalid:
		return nil, fmt.Errorf("invalid rules")
	default:
		return nil, nil
	}
}
func (s *sensorRunner) RunInput(_ context.Context, b []byte, args ...string) ([]byte, error) {
	s.inputs = append(s.inputs, b)
	s.calls = append(s.calls, args)
	return nil, nil
}
func TestSuricataStagingValidationAndPassiveOnly(t *testing.T) {
	for _, invalid := range []bool{true, false} {
		runner := &sensorRunner{invalid: invalid}
		err := installSensor(context.Background(), runner, "node-1", "jasonish/suricata:8.0", "eth0", "192.0.2.1/32", "")
		if (err != nil) != invalid {
			t.Fatal(err)
		}
		started := false
		for _, args := range runner.calls {
			cmd := strings.Join(args, " ")
			if strings.Contains(cmd, "docker run -d") {
				started = true
			}
			if strings.Contains(cmd, "--privileged") || strings.Contains(cmd, " -q ") {
				t.Fatal("sensor used blocking or privileged mode")
			}
		}
		if started == invalid {
			t.Fatal("invalid sensor was started")
		}
	}
	if err := installSensor(context.Background(), &sensorRunner{}, "node-1", "jasonish/suricata:8.0", "eth0", "192.0.2.1/32", "drop tcp any any -> any any (sid:1;)"); err == nil {
		t.Fatal("blocking rule allowed")
	}
}
