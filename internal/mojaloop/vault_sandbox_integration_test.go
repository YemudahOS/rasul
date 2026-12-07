package mojaloop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Set AMDTK_TEST_VAULT to a Vault executable to exercise the real CLI and Raft server.
func TestManagedSandboxVaultWithLiveVault(t *testing.T) {
	binary := os.Getenv("AMDTK_TEST_VAULT")
	if binary == "" {
		t.Skip("AMDTK_TEST_VAULT is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	keys, err := generateVaultListenerCertificate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, pem := range keys {
		if err := os.WriteFile(filepath.Join(dir, name), pem, 0600); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	clusterListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	clusterAddress := clusterListener.Addr().String()
	clusterListener.Close()
	listener.Close()
	raft := filepath.Join(dir, "raft")
	if err := os.Mkdir(raft, 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`
disable_mlock = true
api_addr = %q
cluster_addr = %q
listener "tcp" {
  address       = %q
  cluster_address = %q
  tls_cert_file = %q
  tls_key_file  = %q
}
storage "raft" {
  path    = %q
  node_id = "amdtk-test"
}
`, "https://"+address, "https://"+clusterAddress, address, clusterAddress, filepath.ToSlash(filepath.Join(dir, "tls.crt")),
		filepath.ToSlash(filepath.Join(dir, "tls.key")), filepath.ToSlash(raft))
	configPath := filepath.Join(dir, "vault.hcl")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, binary, "server", "-config="+configPath)
	log, err := os.Create(filepath.Join(dir, "vault.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	server.Stdout, server.Stderr = log, log
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = server.Process.Kill()
		_ = server.Wait()
	}()

	invoke := func(input []byte, token string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = append(os.Environ(), "VAULT_ADDR=https://"+address, "VAULT_CACERT="+filepath.Join(dir, "ca.crt"),
			"VAULT_TLS_SERVER_NAME="+vaultK3sDNS, "VAULT_SKIP_VERIFY=false", "VAULT_TOKEN="+token)
		cmd.Stdin = bytes.NewReader(input)
		raw, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 2 &&
			(args[0] == "status" || (args[0] == "list" && bytes.Equal(bytes.TrimSpace(raw), []byte("{}"))))) {
			return nil, fmt.Errorf("Vault CLI %s: %s", args[0], bytes.TrimSpace(raw))
		}
		if args[0] == "list" && bytes.Equal(bytes.TrimSpace(raw), []byte("{}")) {
			return []byte("[]"), nil
		}
		return raw, nil
	}
	for deadline := time.Now().Add(15 * time.Second); ; {
		_, err := invoke(nil, "", "status", "-format=json")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			detail, _ := os.ReadFile(log.Name())
			t.Fatalf("local Vault server did not start: %v\n%s", err, detail)
		}
		time.Sleep(200 * time.Millisecond)
	}

	var bootstrapToken string
	c := cluster{}
	c.run = func(_ context.Context, input []byte, tool string, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		switch {
		case tool == "helm" && slices.Contains(args, "list"):
			return []byte(`[{"name":"vault","namespace":"vault","chart":"vault-` + vaultVersion + `","status":"deployed"}]`), nil
		case tool == "helm" && strings.Contains(command, "get values vault"):
			return []byte(`{"server":{"dataStorage":{"enabled":true,"storageClass":"local-path"},"ha":{"enabled":true,"replicas":1,"raft":{"enabled":true,"config":"tls_cert_file=/vault/tls/tls.crt"}}}}`), nil
		case strings.Contains(command, "--namespace vault get service"):
			return []byte("service/vault\n"), nil
		case strings.Contains(command, "get pvc data-vault-0"):
			return []byte("local-vault-pvc"), nil
		case strings.Contains(command, "get secret "+mcmVaultTrustSecret):
			return []byte(base64.StdEncoding.EncodeToString(keys["ca.crt"])), nil
		case strings.Contains(command, "--namespace mcm-test get"):
			return nil, nil
		case strings.Contains(command, "vault status -format=json"):
			return invoke(nil, "", "status", "-format=json")
		case strings.Contains(command, "vault operator init"):
			out, err := invoke(nil, "", "operator", "init", "-format=json", "-key-shares=3", "-key-threshold=2")
			if err == nil {
				var result sandboxVaultRecovery
				if json.Unmarshal(out, &result) != nil || result.Token == "" {
					t.Fatal("Vault init returned no bootstrap token")
				}
				bootstrapToken = result.Token
			}
			return out, err
		case strings.Contains(command, "vault write -format=json sys/unseal -"):
			return invoke(input, "", "write", "-format=json", "sys/unseal", "-")
		default:
			if i := slices.Index(args, "vault-admin"); i >= 0 {
				token, payload, _ := bytes.Cut(input, []byte{'\n'})
				cli := args[i+2:]
				if cli[0] == "write" && slices.Contains(cli, "auth/kubernetes/config") {
					// The standalone test server has no Kubernetes service account files.
					podConfig := map[string]any{}
					if err := json.Unmarshal(payload, &podConfig); err != nil {
						t.Fatal(err)
					}
					podConfig["disable_local_ca_jwt"] = true
					podConfig["kubernetes_ca_cert"] = string(keys["ca.crt"])
					payload, _ = json.Marshal(podConfig)
				}
				return invoke(payload, string(token), cli...)
			}
			t.Fatalf("unexpected %s command in sandbox integration test", tool)
			return nil, nil
		}
	}
	d := &dashboard{cluster: c, bootstrap: &ubuntuSetup{}, vaultFile: filepath.Join(dir, "vault.json")}
	req := environmentRequest{environmentSettings: environmentSettings{MCMURL: "https://mcm.example.com"}, SandboxMCM: true}
	progress := func(line string) { t.Log(line) }
	if err := d.ensureHubVault(ctx, req, progress); err != nil {
		t.Fatal(err)
	}
	if got := d.configuredCluster().vault; got.Address == "" || got.CASecret != mcmVaultTrustSecret {
		t.Fatal("the Vault connection settings were not saved")
	}
	record, err := readSandboxVaultRecovery(d.sandboxVaultRecoveryPath(), "local-vault-pvc")
	if err != nil || len(record.Shares) != 3 || record.Token != "" {
		t.Fatalf("unexpected saved recovery state: %v", err)
	}
	if _, err := invoke(nil, bootstrapToken, "token", "lookup", "-format=json"); err == nil {
		t.Fatal("the initial Vault token still works after setup")
	}
	if err := d.ensureHubVault(ctx, req, progress); err != nil {
		t.Fatalf("could not resume Vault setup: %v", err)
	}
}
