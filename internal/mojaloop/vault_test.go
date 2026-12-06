package mojaloop

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVaultProbeReportsUnavailableAsStatus(t *testing.T) {
	const password = "test-operator-password"
	target := cluster{run: func(_ context.Context, _ []byte, command string, args ...string) ([]byte, error) {
		if command != "kubectl" || !slices.Contains(args, "vault-0") {
			t.Fatalf("unexpected probe command: %s %v", command, args)
		}
		return nil, errors.New(`pods "vault-0" not found`)
	}}
	d := newDashboard(context.Background(), target, password)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9080/api/vault/health",
		strings.NewReader(`{"address":"https://vault.vault.svc.cluster.local:8200"}`))
	req.SetBasicAuth("operator", password)
	req.Header.Set("Origin", "http://127.0.0.1:9080")
	response := httptest.NewRecorder()
	d.routes().ServeHTTP(response, req)
	var report struct{ State, Detail string }
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || response.Code != http.StatusOK ||
		report.State != "Unavailable" || !strings.Contains(report.Detail, `pods "vault-0" not found`) {
		t.Fatalf("expected Vault probe details, got HTTP %d %s", response.Code, response.Body)
	}
}

func TestVaultProbeReportsContainerStartupFailure(t *testing.T) {
	for _, item := range []struct{ pod, detail string }{
		{`{"conditions":[{"type":"PodScheduled","status":"False","message":"pod has unbound persistent volumes"}]}`, "unbound persistent volumes"},
		{`{"containerStatuses":[{"name":"vault","state":{"waiting":{"reason":"ImagePullBackOff","message":"image pull failed"}}}]}`, "ImagePullBackOff"},
		{`{"containerStatuses":[{"name":"vault","state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":1}}}]}`, "CrashLoopBackOff). Previous exit code 1"},
		{`{"phase":"Running","containerStatuses":[{"name":"vault","state":{"running":{}}}]}`, "unable to upgrade connection"},
	} {
		t.Run(item.detail, func(t *testing.T) {
			target := cluster{run: func(_ context.Context, _ []byte, command string, args ...string) ([]byte, error) {
				if command != "kubectl" || !slices.Contains(args, vaultPodName) {
					t.Fatalf("unexpected command: %s %v", command, args)
				}
				if slices.Contains(args, "exec") {
					return nil, errors.New(`unable to upgrade connection: container not found ("vault")`)
				}
				return []byte(`{"status":` + item.pod + `}`), nil
			}}
			_, err := target.checkVault(context.Background(), defaultVaultSettings().Address, "")
			if err == nil || !strings.Contains(err.Error(), item.detail) {
				t.Fatalf("probe returned %v, want %q", err, item.detail)
			}
		})
	}
}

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

func TestPrepareK3sVaultTLSCreatesAndReusesSecrets(t *testing.T) {
	secrets := map[string]map[string][]byte{}
	writes := 0
	target := cluster{run: func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "namespace") {
			return []byte("namespace/exists"), nil
		}
		namespaceIndex := slices.Index(args, "--namespace")
		namespace := args[namespaceIndex+1]
		if slices.Contains(args, "get") {
			name := args[slices.Index(args, "secret")+1]
			data := secrets[namespace+"/"+name]
			if data == nil {
				return nil, nil
			}
			return json.Marshal(map[string]any{"data": data})
		}
		if !slices.Contains(args, "create") {
			t.Fatalf("unexpected command: %v", args)
		}
		var secret struct {
			Metadata struct{ Name string }
			Data     map[string][]byte
		}
		if err := json.Unmarshal(input, &secret); err != nil {
			t.Fatalf("parse Secret stdin: %v", err)
		}
		writes++
		secrets[namespace+"/"+secret.Metadata.Name] = secret.Data
		return nil, nil
	}}
	for range 2 {
		if err := target.ensureVaultK3sTLS(context.Background(), func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	listener := secrets["vault/vault-tls"]
	trust := secrets["mcm-test/mcm-vault-ca"]
	pair, err := tls.X509KeyPair(listener["tls.crt"], listener["tls.key"])
	if writes != 2 || len(trust) != 1 || err != nil || !vaultCertificateTrusted(pair, trust["ca.crt"], time.Now()) {
		t.Fatalf("expected one listener and one public trust Secret, got %d writes and %v", writes, err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.IsCA || leaf.VerifyHostname(vaultK3sDNS) != nil || leaf.VerifyHostname("mcm.example.com") == nil {
		t.Fatal("the listener certificate must cover only the internal Vault hostname and have no CA flag")
	}
	combined := append(slices.Clone(trust["ca.crt"]), listener["tls.key"]...)
	if string(vaultPublicTrustBundle(combined)) != string(trust["ca.crt"]) {
		t.Fatal("the public trust bundle must discard private key blocks")
	}
}

func TestVaultOperatorAcceptsOnlyEncryptedRecoveryOutput(t *testing.T) {
	ciphertext := base64.StdEncoding.EncodeToString([]byte{0xc1, 1, 0})
	record := encryptedVaultInitialization{Shares: []string{ciphertext, ciphertext, ciphertext}, Token: ciphertext}
	if !validEncryptedVaultInitialization(record) {
		t.Fatal("rejected output with PGP-encrypted packets")
	}
	record.Token = "hvs.fakeRootToken"
	if validEncryptedVaultInitialization(record) {
		t.Fatal("accepted a plaintext root token")
	}
}

func TestVaultMCMSetupRecognizesEmptyAndExistingIssuers(t *testing.T) {
	for _, expected := range []bool{false, true} {
		var commands int
		target := cluster{run: func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
			commands++
			if string(input) != "temporary-token\n" || slices.Contains(args, "temporary-token") {
				t.Fatal("Vault token must be sent through stdin")
			}
			switch args[len(args)-1] {
			case "pki/issuers":
				if expected {
					return []byte(`["existing-issuer"]`), nil
				}
				return nil, errors.New("No value found at pki/issuers")
			case "pki/issuer/default":
				return []byte(`{"data":{"issuer_id":"existing-issuer"}}`), nil
			default:
				t.Fatalf("unexpected Vault command: %v", args)
				return nil, nil
			}
		}}
		admin := vaultMCMAdmin{cluster: target, token: "temporary-token"}
		found, err := admin.hasDefaultIssuer(context.Background(), "pki")
		if err != nil || found != expected || (!found && commands != 1) {
			t.Fatalf("got %t after %d commands, error %v", found, commands, err)
		}
	}
}

func TestVaultMCMPolicyAddsExactOnboardingWhitelistPath(t *testing.T) {
	for _, item := range []struct {
		name, policy   string
		update, reject bool
	}{
		{"previous managed policy", previousVaultMCMPolicy, true, false},
		{"current managed policy", vaultMCMPolicy, false, false},
		{"custom policy", `path "site/*" { capabilities = ["read"] }`, false, true},
	} {
		t.Run(item.name, func(t *testing.T) {
			updated := false
			target := cluster{run: func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "read") {
					return json.Marshal(map[string]any{"data": map[string]string{"policy": item.policy}})
				}
				_, payload, _ := strings.Cut(string(input), "\n")
				var config struct{ Policy string }
				if err := json.Unmarshal([]byte(payload), &config); err != nil || !strings.HasPrefix(config.Policy, previousVaultMCMPolicy) ||
					!strings.Contains(config.Policy, `path "secret/whitelist_pm4mls" {`) {
					t.Fatal("did not add the exact whitelist write path to the managed policy")
				}
				updated = true
				return nil, nil
			}}
			admin := vaultMCMAdmin{cluster: target, token: "temporary-token"}
			err := admin.ensureVaultMCMPolicy(context.Background())
			if updated != item.update || (err != nil) != item.reject {
				t.Fatalf("updated: %t, error: %v", updated, err)
			}
		})
	}
}
