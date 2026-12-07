package mojaloop

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBootstrapChecksDownloadBeforeUse(t *testing.T) {
	const url = "https://example.test/installer.sh"
	body := []byte("installer fixture")
	destination := filepath.Join(t.TempDir(), "installer.sh")
	b := ubuntuSetup{cluster: cluster{run: func(_ context.Context, _ []byte, command string, args ...string) ([]byte, error) {
		if command != "curl" || args[len(args)-1] != url || !slices.Contains(args, "=https") {
			t.Fatalf("unexpected download command: %s %v", command, args)
		}
		return nil, os.WriteFile(destination, body, 0600)
	}}}
	if err := b.download(context.Background(), url, destination, fmt.Sprintf("%x", sha256.Sum256(body))); err != nil {
		t.Fatal(err)
	}
	if err := b.download(context.Background(), url, destination, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted a download with the wrong checksum")
	}
}

func TestUbuntuSetupReusesLocalClusterAndDeploysInOrder(t *testing.T) {
	const config = "local K3s admin configuration"
	dir := t.TempDir()
	admin := filepath.Join(dir, "admin.yaml")
	local := filepath.Join(dir, ".kube", "rasul-k3s.yaml")
	if err := os.WriteFile(admin, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var installed []string
	c := cluster{
		context: "default", kubeconfig: local, namespace: "mojaloop",
		switchRelease: "switch", backendRelease: "backend", timeout: time.Minute,
	}
	c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		switch {
		case program == "systemctl" && slices.Equal(args, []string{"is-active", "--quiet", "k3s"}):
			return nil, nil
		case program == "kubectl" && slices.Contains(args, "wait"):
			data, err := os.ReadFile(local)
			if err != nil || string(data) != config || !slices.Contains(args, "--for=condition=Ready") {
				t.Fatalf("node readiness before usable kubeconfig: %v, %s", err, data)
			}
		case program == "helm" && slices.Contains(args, "list"):
			if len(installed) == 2 {
				return []byte(`[{"name":"switch","namespace":"mojaloop","chart":"mojaloop-16.0.0","status":"deployed"}]`), nil
			}
			if len(installed) > 0 {
				return []byte(`[{"name":"backend","chart":"example-mojaloop-backend-16.0.0","status":"deployed"}]`), nil
			}
			return []byte("[]"), nil
		case program == "helm" && slices.Contains(args, "show"):
			return []byte("image: bitnami/mongodb:6.0.1\nclassName: \"nginx\"\n"), nil
		case program == "helm" && args[0] == "install":
			installed = append(installed, args[1])
		case program == "helm" && slices.Contains(args, "upgrade") && slices.Contains(args, financeRelease):
			installed = append(installed, financeRelease)
		default:
			t.Fatalf("unexpected command %s %v", program, args)
		}
		return nil, nil
	}
	b := ubuntuSetup{cluster: c, adminConfig: admin, root: true, arch: "amd64", find: func(tool string) (string, error) {
		return "/usr/local/bin/" + tool, nil
	}}
	if err := b.apply(context.Background(), func(string) {}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(installed, []string{"backend", "switch", financeRelease}) {
		t.Fatalf("unexpected deployment order: %v", installed)
	}
}

func TestUbuntuSetupRejectsMissingK3sWithExistingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other-cluster.yaml")
	if err := os.WriteFile(path, []byte("existing cluster"), 0600); err != nil {
		t.Fatal(err)
	}
	b := ubuntuSetup{cluster: cluster{kubeconfig: path}, find: func(string) (string, error) {
		return "", errors.New("not installed")
	}}
	if err := b.apply(context.Background(), func(string) {}); err == nil {
		t.Fatal("existing configuration was not protected")
	}
}

func TestWriteKubeconfigPreservesExistingCluster(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".kube", "rasul-k3s.yaml")
	if err := writeKubeconfig(path, []byte("local cluster")); err != nil {
		t.Fatal(err)
	}
	if err := writeKubeconfig(path, []byte("local cluster")); err != nil {
		t.Fatal(err)
	}
	if err := writeKubeconfig(path, []byte("different cluster")); err == nil {
		t.Fatal("accepted a conflicting cluster config")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "local cluster" {
		t.Fatalf("original kubeconfig was not preserved: %v, %s", err, data)
	}
}

func TestUbuntuSetupUnavailableAndCrossOrigin(t *testing.T) {
	const password = "sandbox-operator-password"
	d := newDashboard(context.Background(), cluster{}, password)
	d.setupUnavailable = "Ubuntu required"
	handler := d.routes()
	for _, tc := range []struct {
		origin string
		want   int
	}{{"http://localhost:9080", http.StatusConflict}, {"http://external.example", http.StatusForbidden}} {
		r := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/setup", strings.NewReader("{}"))
		r.Header.Set("Origin", tc.origin)
		r.SetBasicAuth("operator", password)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("origin %s: got %d, want %d", tc.origin, w.Code, tc.want)
		}
	}
}
