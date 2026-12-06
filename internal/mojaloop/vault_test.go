package mojaloop

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVaultStatusChecksTLSAndReadsSealedResponse(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sys/health" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Vault request: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"initialized":true,"sealed":true}`))
	}))
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	target := cluster{run: func(_ context.Context, _ []byte, bin string, args ...string) ([]byte, error) {
		if bin != "kubectl" || !slices.Contains(args, "vault-ca") {
			t.Fatalf("unexpected trust bundle lookup: %s %v", bin, args)
		}
		return []byte(base64.StdEncoding.EncodeToString(cert)), nil
	}}
	if _, err := target.checkVault(context.Background(), server.URL, ""); err == nil {
		t.Fatal("accepted a Vault TLS certificate without a trusted CA")
	} else if !strings.Contains(err.Error(), x509.UnknownAuthorityError{}.Error()) {
		t.Fatalf("expected a certificate trust error, got %v", err)
	}
	status, err := target.checkVault(context.Background(), server.URL, "vault-ca")
	if err != nil || status.state() != "Sealed" {
		t.Fatalf("unexpected Vault status: %s, %v", status.state(), err)
	}
}

func TestVaultSettingsPersistAndMountPublicCA(t *testing.T) {
	cfg := defaultVaultSettings()
	cfg.CASecret = "vault-ca"
	file := filepath.Join(t.TempDir(), "vault.json")
	if err := writeSettings(file, cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := readVaultSettings(file); err != nil || got != cfg {
		t.Fatalf("read Vault settings: %#v, %v", got, err)
	}
	patch := cfg.deploymentArgs("deployment/mcm-connection-manager-api")
	if !json.Valid([]byte(patch[len(patch)-1])) || !strings.Contains(patch[len(patch)-1], `"secretName":"vault-ca"`) ||
		!strings.Contains(patch[len(patch)-1], `"name":"VAULT_K8S_ROLE","value":"mcm"`) {
		t.Fatalf("unexpected deployment patch: %v", patch)
	}
	for _, address := range []string{"http://vault.example.com", "https://vault.example.com/path", "https://token@vault.example.com", "https://bad,name"} {
		if _, err := normalizeVaultAddress(address); err == nil {
			t.Errorf("accepted Vault endpoint %q", address)
		}
	}
}

func TestVaultChartRequiresTLSListener(t *testing.T) {
	config := `data:
  extraconfig-from-values.hcl: |-
    listener "tcp" {
      tls_disable = 0
      tls_cert_file = "/vault/userconfig/tls/tls.crt"
      tls_key_file = "/vault/userconfig/tls/tls.key"
    }`
	if !checkVaultListener([]byte(config)) {
		t.Fatal("rejected a Vault listener configured for TLS")
	}
	if checkVaultListener([]byte(strings.Replace(config, "tls_disable = 0", "tls_disable = 1", 1))) ||
		checkVaultListener([]byte(strings.Replace(config, "tls_key_file", "# tls_key_file", 1))) {
		t.Fatal("accepted a listener without working TLS settings")
	}
}
