package mojaloop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type sandboxVaultRecovery struct {
	StorageUID string   `json:"storage_uid"`
	Shares     []string `json:"unseal_keys_b64"`
	Token      string   `json:"root_token,omitempty"`
}

func (d *dashboard) managedSandboxVault(ctx context.Context, c cluster, cfg vaultSettings) (string, error) {
	if d.bootstrap == nil || d.vaultFile == "" || cfg.Address != defaultVaultSettings().Address || cfg.CASecret != mcmVaultTrustSecret {
		return "", nil
	}
	releases, err := c.releases(ctx, vaultNamespace)
	if err != nil {
		return "", err
	}
	pinned := false
	for _, r := range releases {
		if r.Name == vaultChart && r.Chart == vaultChart+"-"+vaultVersion && r.Status == "deployed" {
			pinned = true
			break
		}
	}
	if !pinned {
		return "", nil
	}
	out, err := c.helm(ctx, "get", "values", vaultChart, "--namespace", vaultNamespace, "-o", "json")
	if err != nil {
		return "", fmt.Errorf("verify the sandbox Vault profile: %w", err)
	}
	var values struct {
		Server struct {
			DataStorage struct {
				Enabled      bool
				StorageClass string
			}
			HA struct {
				Enabled  bool
				Replicas int
				Raft     struct {
					Enabled bool
					Config  string
				}
			}
		}
	}
	if err := json.Unmarshal(out, &values); err != nil {
		return "", errors.New("could not read the Vault release settings")
	}
	server := values.Server
	if !server.DataStorage.Enabled || server.DataStorage.StorageClass != "local-path" ||
		!server.HA.Enabled || server.HA.Replicas != 1 || !server.HA.Raft.Enabled ||
		!strings.Contains(server.HA.Raft.Config, "/vault/tls/tls.crt") {
		return "", nil
	}
	raw, err := c.kubectl(ctx, nil, "--namespace", vaultNamespace, "get", "pvc", "data-"+vaultPodName, "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return "", fmt.Errorf("identify the sandbox Vault storage: %w", err)
	}
	if uid := strings.TrimSpace(string(raw)); uid != "" {
		return uid, nil
	}
	return "", errors.New("the sandbox Vault storage has no Kubernetes UID")
}

func (d *dashboard) sandboxVaultRecoveryPath() string {
	return d.vaultFile + ".sandbox-recovery.json"
}

func readSandboxVaultRecovery(path, uid string) (sandboxVaultRecovery, error) {
	var recovery sandboxVaultRecovery
	info, err := os.Lstat(path)
	if err != nil {
		return recovery, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) || info.Size() > 16384 {
		return recovery, errors.New("sandbox Vault recovery must be a private regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return recovery, errors.New("could not read sandbox Vault recovery")
	}
	defer clear(raw)
	if json.Unmarshal(raw, &recovery) != nil || recovery.StorageUID != uid || !recovery.valid() {
		return sandboxVaultRecovery{}, errors.New("saved sandbox Vault recovery does not match this Vault storage")
	}
	return recovery, nil
}

func (r sandboxVaultRecovery) valid() bool {
	if len(r.Shares) != 3 || (r.Token != "" && (len(r.Token) < 8 || !mcmRequestToken(r.Token))) {
		return false
	}
	seen := make(map[string]bool, len(r.Shares))
	for _, share := range r.Shares {
		raw, err := base64.StdEncoding.DecodeString(share)
		valid := err == nil && len(raw) >= 16 && len(raw) <= 96 && !seen[share]
		clear(raw)
		if !valid {
			return false
		}
		seen[share] = true
	}
	return true
}

func (c cluster) initializeSandboxVault(ctx context.Context, path, uid string) (sandboxVaultRecovery, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return sandboxVaultRecovery{}, errors.New("could not prepare private sandbox Vault recovery storage")
	}
	pending := path + ".pending"
	file, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return sandboxVaultRecovery{}, errors.New("could not reserve a private recovery file before Vault initialization")
	}
	defer file.Close()
	privateCtx := context.WithValue(ctx, operationLoggerKey{}, (func(string))(nil))
	raw, err := c.vaultOperatorCLI(privateCtx, nil, "vault operator init -format=json -key-shares=3 -key-threshold=2")
	if err != nil {
		// Another attempt checks Vault's live initialization state first.
		_ = file.Close()
		_ = os.Remove(pending)
		return sandboxVaultRecovery{}, errors.New("Vault did not complete sandbox initialization")
	}
	defer clear(raw)
	var recovery sandboxVaultRecovery
	if json.Unmarshal(raw, &recovery) != nil || recovery.Token == "" || !recovery.valid() {
		return sandboxVaultRecovery{}, errors.New("Vault initialized but returned unreadable sandbox recovery material")
	}
	recovery.StorageUID = uid
	if err := json.NewEncoder(file).Encode(recovery); err != nil {
		return sandboxVaultRecovery{}, errors.New("could not save the sandbox Vault recovery file")
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return sandboxVaultRecovery{}, errors.New("could not finalize the sandbox Vault recovery file")
	}
	if err := os.Rename(pending, path); err != nil {
		return sandboxVaultRecovery{}, errors.New("could not promote the saved sandbox Vault recovery file")
	}
	return recovery, nil
}

func (d *dashboard) sandboxVaultCredentials(ctx context.Context, c cluster, cfg vaultSettings, health vaultHealth, uid string, progress func(string)) (sandboxVaultRecovery, error) {
	path := d.sandboxVaultRecoveryPath()
	recovery, err := readSandboxVaultRecovery(path, uid)
	if errors.Is(err, os.ErrNotExist) {
		recovery, err = readSandboxVaultRecovery(path+".pending", uid)
		if err == nil {
			if err := os.Rename(path+".pending", path); err != nil {
				return sandboxVaultRecovery{}, errors.New("could not promote the saved sandbox Vault recovery file")
			}
		}
	}
	if health.state() == "Needs initialization" {
		if !errors.Is(err, os.ErrNotExist) {
			return sandboxVaultRecovery{}, errors.New("sandbox recovery already exists; check the Vault storage before initializing")
		}
		progress("Initializing Vault and saving recovery shares in a private file on the AMDTK server")
		recovery, err = c.initializeSandboxVault(ctx, path, uid)
		if err != nil {
			return sandboxVaultRecovery{}, err
		}
		health, err = c.checkVault(ctx, cfg.Address, cfg.CASecret)
	}
	if err != nil {
		return sandboxVaultRecovery{}, err
	}
	if health.state() == "Sealed" {
		progress("Unsealing the managed sandbox Vault")
		for _, share := range recovery.Shares {
			input, _ := json.Marshal(map[string]string{"key": share})
			_, _ = c.vaultOperatorCLI(ctx, input, "vault write -format=json sys/unseal -")
			clear(input)
			health, err = c.checkVault(ctx, cfg.Address, cfg.CASecret)
			if err != nil {
				return sandboxVaultRecovery{}, err
			}
			if health.state() != "Sealed" {
				break
			}
		}
	}
	if strings.HasPrefix(health.state(), "Unsealed") && health.Standby {
		progress("Waiting for the single-node Vault to become active")
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for health.Standby {
			select {
			case <-wait.Done():
				return sandboxVaultRecovery{}, errors.New("the sandbox Vault is unsealed but did not become active")
			case <-ticker.C:
				health, err = c.checkVault(wait, cfg.Address, cfg.CASecret)
				if err != nil {
					return sandboxVaultRecovery{}, err
				}
			}
		}
	}
	if health.state() != "Unsealed" {
		return sandboxVaultRecovery{}, errors.New("managed sandbox Vault did not unseal with its saved recovery shares")
	}
	return recovery, nil
}

func (d *dashboard) revokeSandboxVaultToken(ctx context.Context, c cluster, recovery sandboxVaultRecovery) error {
	if recovery.Token == "" {
		return nil
	}
	admin := vaultMCMAdmin{cluster: c, token: recovery.Token}
	if _, err := admin.cli(ctx, nil, "token", "revoke", "-self"); err != nil && !strings.Contains(err.Error(), "Code: 403") {
		return errors.New("could not revoke the sandbox Vault bootstrap token; resume deployment to retry")
	}
	recovery.Token = ""
	if err := writeSettings(d.sandboxVaultRecoveryPath(), recovery); err != nil {
		return errors.New("could not remove the bootstrap token from the private Vault recovery file")
	}
	return nil
}
