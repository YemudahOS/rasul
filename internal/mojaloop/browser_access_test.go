package mojaloop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestBrowserAccessOnProxiedDashboard(t *testing.T) {
	const password = "sandbox-operator-password"
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" || !slices.Contains(args, target.participantsPath()) {
			t.Fatalf("unexpected command: %s %v", program, args)
		}
		return []byte(`[{"name":"hub","isActive":1},{"name":"testfsp","isActive":1}]`), nil
	}
	d := newDashboard(context.Background(), target, password)
	d.publicOrigin, _ = parsePublicOrigin("https://rasul.example.com")
	d.cluster.toolkitURL = "https://toolkit.example.com"
	handler := d.routes()
	for _, tc := range []struct {
		path, want string
		auth       bool
		status     int
	}{
		{"/api/browser-access", `"proxied":true,"toolkitURL":"https://toolkit.example.com"`, true, 200},
		{"/api/hub/participants", `[{"id":"testfsp","active":true,"deployable":true}]`, true, 200},
		{"/api/hub/participants", "sign in to AMDTK", false, 401},
	} {
		r := httptest.NewRequest(http.MethodGet, d.publicOrigin.url+tc.path, nil)
		r.RemoteAddr = "127.0.0.1:49152"
		r.Header.Set("X-Forwarded-Proto", "https")
		if tc.auth {
			r.SetBasicAuth("operator", password)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("%s: got %d %s", tc.path, w.Code, w.Body)
		}
	}
}
