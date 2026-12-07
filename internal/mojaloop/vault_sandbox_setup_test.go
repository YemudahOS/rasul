package mojaloop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedSandboxVaultInitializesUnsealsAndReusesRecovery(t *testing.T) {
	listener, err := generateVaultListenerCertificate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const uid = "sandbox-vault-pvc"
	const token = "sandbox-initial-root-token"
	shares := make([]string, 3)
	for i := range shares {
		shares[i] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{byte(i + 1)}, 33))
	}
	initialized, sealed := false, true
	initCount := 0
	submitted := map[string]bool{}
	revoked := false
	c := cluster{}
	c.run = func(_ context.Context, input []byte, tool string, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		switch {
		case tool == "helm" && strings.Contains(command, "list"):
			return []byte(`[{"name":"vault","namespace":"vault","chart":"vault-` + vaultVersion + `","status":"deployed"}]`), nil
		case tool == "helm" && strings.Contains(command, "get values vault"):
			return []byte(`{"server":{"dataStorage":{"enabled":true,"storageClass":"local-path"},"ha":{"enabled":true,"replicas":1,"raft":{"enabled":true,"config":"tls_cert_file=/vault/tls/tls.crt"}}}}`), nil
		case strings.Contains(command, "get pvc data-vault-0"):
			return []byte(uid), nil
		case strings.Contains(command, "get secret "+mcmVaultTrustSecret):
			return []byte(base64.StdEncoding.EncodeToString(listener["ca.crt"])), nil
		case strings.Contains(command, "vault operator init"):
			initCount++
			initialized = true
			return json.Marshal(sandboxVaultRecovery{Shares: shares, Token: token})
		case strings.Contains(command, "vault status -format=json"):
			return json.Marshal(map[string]bool{"initialized": initialized, "sealed": sealed})
		case strings.Contains(command, "sys/unseal"):
			var req map[string]string
			if err := json.Unmarshal(input, &req); err != nil {
				t.Fatal(err)
			}
			submitted[req["key"]] = true
			sealed = len(submitted) < 2
			return nil, nil
		case strings.Contains(command, "token revoke -self"):
			if string(input) != token+"\n" {
				t.Fatal("the bootstrap token must be supplied via stdin")
			}
			revoked = true
			return nil, nil
		default:
			t.Fatalf("unexpected sandbox Vault command: %s %s", tool, command)
			return nil, nil
		}
	}
	ctx := context.Background()
	d := &dashboard{vaultFile: filepath.Join(t.TempDir(), "vault.json"), bootstrap: &ubuntuSetup{}}
	cfg := defaultVaultSettings()
	cfg.CASecret = mcmVaultTrustSecret
	gotUID, err := d.managedSandboxVault(ctx, c, cfg)
	if err != nil || gotUID != uid {
		t.Fatalf("sandbox Vault not identified: %q %v", gotUID, err)
	}
	progress := func(line string) {
		if strings.Contains(line, token) || strings.Contains(line, shares[0]) {
			t.Fatal("Vault credentials leaked to operation logs")
		}
	}
	run := func() sandboxVaultRecovery {
		t.Helper()
		health, err := c.checkVault(ctx, cfg.Address, cfg.CASecret)
		if err != nil {
			t.Fatal(err)
		}
		recovery, err := d.sandboxVaultCredentials(ctx, c, cfg, health, uid, progress)
		if err != nil {
			t.Fatal(err)
		}
		return recovery
	}
	got := run()
	if got.Token != token || initCount != 1 || len(submitted) != 2 || sealed {
		t.Fatal("sandbox Vault did not initialize and unseal")
	}
	if err := d.revokeSandboxVaultToken(ctx, c, got); err != nil || !revoked {
		t.Fatalf("bootstrap token was not revoked: %v", err)
	}
	sealed, submitted = true, map[string]bool{}
	got = run()
	if got.Token != "" || initCount != 1 || len(submitted) != 2 || sealed {
		t.Fatal("retry did not reuse the saved shares without the token")
	}
	path := d.sandboxVaultRecoveryPath()
	if _, err := readSandboxVaultRecovery(path, "different-pvc"); err == nil {
		t.Fatal("recovery accepted the wrong storage UID")
	}
	if _, err := readSandboxVaultRecovery(path+".pending", uid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initialization left a pending file: %v", err)
	}
}
