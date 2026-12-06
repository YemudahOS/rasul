package mojaloop

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublicOrigin(t *testing.T) {
	for _, raw := range []string{
		"http://rasul.example.com", "https://rasul.example.com/prefix", "https://user@rasul.example.com",
		"https://rasul.example.com?", "https://rasul.example.com#", "https://rasul.example.com:65536",
		"https://rasul.example.com:0443", "https://localhost", "https://[::1]",
	} {
		if _, err := parsePublicOrigin(raw); err == nil {
			t.Errorf("accepted invalid public origin %q", raw)
		}
	}
	got, err := parsePublicOrigin("https://Rasul.Example.com:443/")
	if err != nil || got.url != "https://rasul.example.com" {
		t.Fatalf("unexpected normalized origin: %+v, %v", got, err)
	}
}

func TestDashboardBehindLocalHTTPSProxy(t *testing.T) {
	const password = "sandbox-operator-password"
	const local = "127.0.0.1:41234"
	const public = "https://rasul.example.com"
	d := newDashboard(context.Background(), cluster{}, password)
	d.publicOrigin, _ = parsePublicOrigin(public)
	handler := d.routes()
	for _, tc := range []struct {
		name, method, host, peer, protocol, origin string
		auth                                       bool
		want                                       int
	}{
		{"proxy page", "GET", "rasul.example.com", local, "https", "", true, 200},
		{"proxy requires password", "GET", "rasul.example.com", local, "https", "", false, 401},
		{"approved browser action", "POST", "rasul.example.com:443", local, "https", public, true, 200},
		{"foreign origin", "POST", "rasul.example.com", local, "https", "https://other.example", true, 403},
		{"missing origin", "POST", "rasul.example.com", local, "https", "", true, 403},
		{"spoofed proxy", "GET", "rasul.example.com", "192.0.2.5:41234", "https", "", true, 403},
		{"plain HTTP proxy", "GET", "rasul.example.com", local, "http", "", true, 403},
		{"unknown host", "GET", "other.example", local, "https", "", true, 403},
		{"proxied loopback host", "GET", "localhost:9080", local, "https", "", true, 403},
		{"existing tunnel", "POST", "127.0.0.1:19081", local, "", "http://127.0.0.1:19081", true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/forwards/mcm", strings.NewReader(`{"action":"stop"}`))
			if tc.method == "GET" {
				r.URL.Path = "/api/operation"
			}
			r.RemoteAddr = tc.peer
			if tc.protocol != "" {
				r.Header.Set("X-Forwarded-Proto", tc.protocol)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.auth {
				r.SetBasicAuth("operator", password)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			if response.Code != tc.want {
				t.Fatalf("status %d, want %d", response.Code, tc.want)
			}
		})
	}
}
