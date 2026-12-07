package mojaloop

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

func TestTazamaStatusUsesRoleClusterAndReportsPendingPackages(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "dfsp-kubeconfig")
	if err := os.WriteFile(kubeconfig, nil, 0600); err != nil {
		t.Fatal(err)
	}
	d := dashboard{role: roleDFSP, roleFile: filepath.Join(dir, "role.json"), dfsp: cluster{
		kubeconfig: kubeconfig,
		context:    "dfsp-context",
		run: func(_ context.Context, _ []byte, command string, args ...string) ([]byte, error) {
			if command != "kubectl" || args[1] != kubeconfig || args[3] != "dfsp-context" {
				t.Fatalf("unexpected cluster command %s %v", command, args)
			}
			if strings.Contains(args[len(args)-1], "/namespaces/tazama-dfsp/") {
				return []byte(`{"status":"UP"}`), nil
			}
			if args[7] != "tazama-dfsp" {
				t.Fatalf("expected the DFSP namespace, got %v", args)
			}
			return []byte(`{"metadata":{"labels":{"rasul.mojaloop.io/tazama-role":"dfsp"}},"status":{"phase":"Active"}}`), nil
		},
	}}
	profile := d.tazamaProfile()
	if err := writeSettings(filepath.Join(profile.dir, "packages.json"), tazamaInstall{Extensions: true}); err != nil {
		t.Fatal(err)
	}
	if err := writeSettings(filepath.Join(profile.dir, "applied-packages.json"), tazamaInstall{}); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	d.tazamaStatus(response, httptest.NewRequest("GET", "/api/tazama", nil))
	var result struct {
		State           string
		Extensions      bool
		PackagesPending bool
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.State != "ready" || result.Extensions || !result.PackagesPending {
		t.Fatalf("unexpected status %d %s", response.Code, response.Body)
	}
}
