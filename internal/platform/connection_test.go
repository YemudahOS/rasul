package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerConnectionLifecycle(t *testing.T) {
	c := testConfig()
	path := filepath.Join(t.TempDir(), "manager-connection.json")
	m, err := openConnection(c, path)
	if err != nil {
		t.Fatal(err)
	}
	m.probe = func(_ context.Context, c Config) ([]byte, error) {
		if c.Manager != "root@165.22.124.181" || c.SSHPort != 2222 {
			t.Fatal("incorrect target")
		}
		return []byte(`{"LocalNodeState":"active","ControlAvailable":true}`), nil
	}
	a := dashboardAPI(t)
	a.Connection = m
	handler := a.Handler()
	body := `{"host":"165.22.124.181","username":"root","port":2222,"password":"private-test-content"}`
	call := func(method, path, body string, authenticated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if authenticated {
			r.Header.Set("Authorization", "Bearer "+a.Token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := call("POST", "/api/v1/manager/connect", body, false); w.Code != 401 {
		t.Fatal("unauthorized write accepted")
	}
	if w := call("POST", "/api/v1/manager/test", body, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("test persisted connection")
	}
	if m.snapshot().Manager != c.Manager {
		t.Fatal("test changed active target")
	}
	if w := call("POST", "/api/v1/manager/connect", body, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	saved, err := openConnection(c, path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.snapshot().Manager != "root@165.22.124.181" || saved.snapshot().SSHPort != 2222 {
		t.Fatal("connection not restored")
	}
	if !readable(saved.snapshot().SSHPasswordFile) {
		t.Fatal("saved password missing")
	}
	w := call("GET", "/api/v1/manager", "", true)
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-test-content") || strings.Contains(w.Body.String(), "ssh-") {
		t.Fatal("private credentials exposed")
	}
	var view map[string]any
	json.Unmarshal(w.Body.Bytes(), &view)
	if view["has_credentials"] != true {
		t.Fatal("credentials status missing")
	}
	m.probe = func(context.Context, Config) ([]byte, error) {
		return []byte(`{"LocalNodeState":"active","ControlAvailable":false}`), nil
	}
	if w := call("POST", "/api/v1/manager/connect", body, true); w.Code != http.StatusConflict {
		t.Fatal("worker accepted as manager")
	}
	restored, err := openConnection(c, path)
	if err != nil || restored.snapshot().SSHPasswordFile != saved.snapshot().SSHPasswordFile {
		t.Fatal("failed probe replaced connection")
	}
	m.probe = func(context.Context, Config) ([]byte, error) {
		return []byte("unexpected remote shell banner\n{}"), nil
	}
	if w := call("POST", "/api/v1/manager/test", body, true); w.Code != 502 || !strings.Contains(w.Body.String(), "unreadable status response") {
		t.Fatal("malformed response misreported as non-manager")
	}
}

func TestConnectionValidation(t *testing.T) {
	m, _ := openConnection(testConfig(), filepath.Join(t.TempDir(), "manager.json"))
	for _, in := range []connectionInput{{Host: "host;id", Username: "root", Port: 22}, {Host: "host", Username: "root", Port: 0}, {Host: "host", Username: "root", Port: 22, Password: "bad\npassword"}} {
		if _, _, err := m.candidate(in); err == nil {
			t.Fatal("invalid settings accepted")
		}
	}
}

func TestPasswordCandidateRetainsHostIdentity(t *testing.T) {
	dir := t.TempDir()
	c := testConfig()
	c.SSHPasswordFile = filepath.Join(dir, "password")
	c.KnownHosts = filepath.Join(dir, "hosts")
	if err := os.WriteFile(c.SSHPasswordFile, []byte("saved-test-password\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pinned := []byte("remembered-host-key\n")
	if err := os.WriteFile(c.KnownHosts, pinned, 0600); err != nil {
		t.Fatal(err)
	}
	m, _ := openConnection(c, filepath.Join(dir, "connection.json"))
	for _, password := range []string{"", "replacement-test-password"} {
		candidate, temp, err := m.candidate(connectionInput{Host: "manager.test", Username: "root", Port: 22, Password: password})
		if err != nil {
			t.Fatal(err)
		}
		if candidate.KnownHosts == c.KnownHosts || candidate.SSHPasswordFile == c.SSHPasswordFile {
			t.Fatal("test must use isolated credentials")
		}
		b, err := os.ReadFile(candidate.KnownHosts)
		if err != nil || string(b) != string(pinned) {
			t.Fatal("host pin lost")
		}
		os.RemoveAll(temp)
	}
}
