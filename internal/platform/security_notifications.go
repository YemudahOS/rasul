package platform

import (
	"bytes"
	"com.rasul/internal/monitoring"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

func publicWebhookClient() *http.Client {
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no webhook address")
		}
		for _, entry := range ips {
			ip := entry.IP
			if ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
				return nil, fmt.Errorf("webhook address is not public")
			}
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}}
	return &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (m *Monitor) securityTick(ctx context.Context, client *http.Client) {
	now := time.Now().UTC()
	m.mu.Lock()
	for id, worker := range m.disk.Workers {
		if worker.Status == "revoked" {
			continue
		}
		last := worker.LastSeen
		if last.IsZero() {
			last = worker.Installed
		}
		if !last.IsZero() && now.Sub(last) > monitoring.StaleAfter {
			m.raise(id, "monitoring_stale", "", "high", "Monitoring heartbeat is missing; current server and container health are unknown", now)
		} else {
			m.resolveCondition(id, "monitoring_stale", now)
		}
	}
	type delivery struct {
		alert securityAlert
		url   string
	}
	deliveries := []delivery{}
	for id, alert := range m.security.Alerts {
		alert.Suppressed = m.security.Settings.Maintenance[alert.Node].After(now) || m.sourceAllowed(alert.Source)
		m.security.Alerts[id] = alert
		if m.security.Settings.Webhook != "" && alert.Status == "open" && !alert.Suppressed && !alert.Delivered && alert.Attempts < 5 && !alert.Next.After(now) && len(deliveries) < 5 {
			deliveries = append(deliveries, delivery{alert: alert, url: m.security.Settings.Webhook})
		}
	}
	_ = m.saveSecurityLocked()
	m.mu.Unlock()
	for _, item := range deliveries {
		payload, _ := json.Marshal(map[string]any{"event": "rasul.security.alert", "alert": item.alert})
		req, err := http.NewRequestWithContext(ctx, "POST", item.url, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Rasul-Alert-ID", fmt.Sprintf("%s-%d", item.alert.ID, item.alert.First.UnixNano()))
		response, err := client.Do(req)
		success := false
		message := "Delivery failed; check the public HTTPS webhook endpoint"
		if err == nil {
			success = response.StatusCode >= 200 && response.StatusCode < 300
			message = fmt.Sprintf("Webhook returned HTTP %d", response.StatusCode)
			response.Body.Close()
		}
		m.mu.Lock()
		if alert, ok := m.security.Alerts[item.alert.ID]; ok {
			alert.Attempts++
			alert.Delivered = success
			alert.Next = time.Now().Add(time.Duration(1<<alert.Attempts) * 30 * time.Second)
			if success {
				alert.DeliveryError = ""
			} else {
				alert.DeliveryError = message
			}
			m.security.Alerts[alert.ID] = alert
			_ = m.saveSecurityLocked()
		}
		m.mu.Unlock()
	}
}
func (m *Monitor) runSecurity(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	client := publicWebhookClient()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.securityTick(ctx, client)
		}
	}
}
