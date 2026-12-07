package mojaloop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

type encryptedVaultInitialization struct {
	Shares []string `json:"unseal_keys_b64"`
	Token  string   `json:"root_token"`
}

func (d *dashboard) initializeK3sVault(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Shares []string `json:"shares"`
		Root   string   `json:"root"`
	}
	if !decodeBoundedRequest(w, r, &req, 131072) || len(req.Shares) != 3 || d.vaultFile == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide three custodians’ base64-encoded public PGP keys and a public key for the administrator"})
		return
	}
	keys := make([]string, 0, 4)
	for _, value := range append(req.Shares, req.Root) {
		key := strings.Join(strings.Fields(value), "")
		decoded, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(decoded) == 0 || len(decoded) > 16384 || !pgpPacketType(decoded, 6) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use base64-encoded binary public PGP exports"})
			return
		}
		keys = append(keys, key)
	}
	if keys[0] == keys[1] || keys[0] == keys[2] || keys[1] == keys[2] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use a distinct public PGP key for each custodian"})
		return
	}
	d.startOperation(w, "vault-initialize", "", "Waiting for Vault initialization", func(ctx context.Context, progress func(string)) error {
		path := d.vaultFile + ".initialization.pgp.json"
		if _, err := os.Stat(path); err == nil {
			return errors.New("an encrypted Vault recovery download already exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return errors.New("could not check encrypted recovery storage")
		}
		out, err := d.cluster.vaultOperatorCLI(ctx, []byte(strings.Join(keys, "\n")+"\n"), `
umask 077
dir="$(mktemp -d)"
trap 'rm -f "$dir/a" "$dir/b" "$dir/c" "$dir/root"; rmdir "$dir"' EXIT
for name in a b c root; do
  IFS= read -r key
  printf '%s' "$key" > "$dir/$name"
done
vault operator init -format=json -key-shares=3 -key-threshold=2 -pgp-keys="$dir/a,$dir/b,$dir/c" -root-token-pgp-key="$dir/root"`)
		if err != nil {
			return errors.New("Vault rejected initialization; check Vault status and the custodian public keys before retrying")
		}
		var encrypted encryptedVaultInitialization
		if err := json.Unmarshal(out, &encrypted); err != nil || !validEncryptedVaultInitialization(encrypted) {
			return errors.New("Vault did not return the expected PGP-encrypted recovery material")
		}
		if err := writeSettings(path, encrypted); err != nil {
			return errors.New("Vault initialized, but AMDTK could not save the encrypted recovery download")
		}
		progress("Vault initialized. Download the PGP-encrypted recovery material from the Vault section.")
		return nil
	})
}

func pgpPacketType(raw []byte, tag byte) bool {
	if len(raw) == 0 || raw[0]&0x80 == 0 {
		return false
	}
	if raw[0]&0x40 != 0 {
		return raw[0]&0x3f == tag
	}
	return (raw[0]>>2)&0x0f == tag
}

func validEncryptedVaultInitialization(record encryptedVaultInitialization) bool {
	if len(record.Shares) != 3 {
		return false
	}
	for _, value := range append(record.Shares, record.Token) {
		ciphertext, err := base64.StdEncoding.DecodeString(value)
		if err != nil || !pgpPacketType(ciphertext, 1) {
			return false
		}
	}
	return true
}

func (d *dashboard) downloadK3sVaultInitialization(w http.ResponseWriter, r *http.Request) {
	if d.vaultFile == "" {
		http.NotFound(w, r)
		return
	}
	raw, err := os.ReadFile(d.vaultFile + ".initialization.pgp.json")
	var record encryptedVaultInitialization
	if err != nil || json.Unmarshal(raw, &record) != nil || !validEncryptedVaultInitialization(record) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=vault-recovery.pgp.json")
	writeJSON(w, http.StatusOK, record)
}

func (d *dashboard) unsealK3sVault(w http.ResponseWriter, r *http.Request) {
	var req struct{ Key string }
	if !decodeRequest(w, r, &req) || len(req.Key) < 16 || len(req.Key) > 256 || strings.ContainsAny(req.Key, "\r\n\x00 ") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter one decrypted Vault unseal share"})
		return
	}
	d.startOperation(w, "vault-unseal", "", "Submitting a Vault unseal share", func(ctx context.Context, progress func(string)) error {
		input, _ := json.Marshal(map[string]string{"key": req.Key})
		defer clear(input)
		if _, err := d.cluster.vaultOperatorCLI(ctx, input, `vault write -format=json sys/unseal -`); err != nil {
			return errors.New("Vault rejected the unseal share")
		}
		health, err := d.cluster.checkVault(ctx, defaultVaultSettings().Address, mcmVaultTrustSecret)
		if err != nil {
			return err
		}
		if health.state() == "Sealed" && health.Threshold > 0 {
			progress(fmt.Sprintf("Vault is sealed. Submitted %d of %d required shares.", health.Progress, health.Threshold))
		} else {
			progress("Vault status: " + health.state())
		}
		return nil
	})
}

func (c cluster) vaultOperatorCLI(ctx context.Context, input []byte, command string) ([]byte, error) {
	tls := fmt.Sprintf(`export VAULT_ADDR=https://127.0.0.1:8200 VAULT_SKIP_VERIFY=false VAULT_CACERT=/vault/tls/ca.crt VAULT_TLS_SERVER_NAME=%s`, vaultK3sDNS)
	return c.kubectl(ctx, input, "--namespace", vaultNamespace, "exec", "-i", vaultPodName,
		"--container", vaultContainer, "--", "sh", "-ec", tls+"\n"+command)
}
