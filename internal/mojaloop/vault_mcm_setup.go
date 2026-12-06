package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const vaultMCMPolicyName = "rasul-mcm"

const previousVaultMCMPolicy = `path "secrets/*" {
  capabilities = ["create", "read", "update", "delete", "list"]
}
path "secret/onboarding_pm4mls/*" {
  capabilities = ["create", "read", "update", "delete", "list"]
}
path "secret/whitelist_pm4mls/*" {
  capabilities = ["create", "read", "update", "delete", "list"]
}
path "secret/whitelist_fsps/*" {
  capabilities = ["create", "read", "update", "delete", "list"]
}
path "pki/ca/pem" { capabilities = ["read"] }
path "pki/ca_chain" { capabilities = ["read"] }
path "pki/issue/server-role" { capabilities = ["update"] }
path "pki/sign/client-role" { capabilities = ["update"] }
path "pki/revoke" { capabilities = ["update"] }
path "pki_int/sign/client-role" { capabilities = ["update"] }
`

const vaultMCMPolicy = previousVaultMCMPolicy + `path "secret/whitelist_pm4mls" {
  capabilities = ["create", "update"]
}
`

func (d *dashboard) configureK3sVaultMCM(w http.ResponseWriter, r *http.Request) {
	var req struct{ Token, Domain string }
	if !decodeRequest(w, r, &req) || len(req.Token) < 8 || len(req.Token) > 512 || strings.ContainsAny(req.Token, "\r\n\x00 ") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a Vault administrator token"})
		return
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	if !dnsSubdomain(domain) || !strings.Contains(domain, ".") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter the DNS domain for Mojaloop certificates, such as mojaloop.example.com"})
		return
	}
	if d.vaultFile == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Vault configuration storage is unavailable"})
		return
	}
	d.startOperation(w, "vault-mcm-setup", "", "Checking the in-cluster Vault service", func(ctx context.Context, progress func(string)) error {
		cfg := defaultVaultSettings()
		cfg.CASecret = mcmVaultTrustSecret
		health, err := d.cluster.checkVault(ctx, cfg.Address, cfg.CASecret)
		if err != nil {
			return err
		}
		if health.state() != "Unsealed" {
			return fmt.Errorf("Vault must be initialized and unsealed before configuring MCM (status: %s)", health.state())
		}
		if err := d.cluster.prepareVaultMCM(ctx, req.Token, domain, progress); err != nil {
			return err
		}
		return d.connectConfiguredMCM(ctx, cfg, progress)
	})
}

type vaultMCMAdmin struct {
	cluster cluster
	token   string
}

func (v vaultMCMAdmin) cli(ctx context.Context, data []byte, args ...string) ([]byte, error) {
	input := append([]byte(v.token+"\n"), data...)
	defer clear(input)
	const command = `IFS= read -r VAULT_TOKEN
export VAULT_TOKEN VAULT_ADDR=https://127.0.0.1:8200 VAULT_SKIP_VERIFY=false
export VAULT_TLS_SERVER_NAME="$1" VAULT_CACERT=/vault/tls/ca.crt
shift
if [ "$1" = list ]; then
  code=0
  output="$(vault "$@" 2>&1)" || code=$?
  if [ "$code" -eq 2 ] && [ "$output" = '{}' ]; then
    printf '%s\n' '[]'
    exit 0
  fi
  if [ "$code" -ne 0 ]; then
    printf '%s\n' "$output" >&2
    exit "$code"
  fi
  printf '%s\n' "$output"
  exit 0
fi
exec vault "$@"`
	return v.cluster.kubectl(ctx, input, append([]string{"--namespace", vaultNamespace, "exec", "-i", vaultPodName,
		"--container", vaultContainer, "--", "sh", "-ec", command, "vault-admin", vaultK3sDNS}, args...)...)
}

func (v vaultMCMAdmin) read(ctx context.Context, path string) (map[string]any, error) {
	out, err := v.cli(ctx, nil, "read", "-format=json", path)
	if err != nil {
		if strings.Contains(err.Error(), "No value found") || strings.Contains(err.Error(), "Code: 404") {
			return nil, nil
		}
		return nil, vaultAdminError("read", path, err)
	}
	var result struct{ Data map[string]any }
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("Vault returned an unreadable result for %s", path)
	}
	return result.Data, nil
}

func (v vaultMCMAdmin) write(ctx context.Context, path string, data map[string]any) ([]byte, error) {
	input, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	out, err := v.cli(ctx, input, "write", "-format=json", path, "-")
	if err != nil {
		return nil, vaultAdminError("configure", path, err)
	}
	return out, nil
}

func vaultAdminError(action, path string, err error) error {
	if strings.Contains(err.Error(), "Code: 403") {
		return fmt.Errorf("Vault administrator token lacks permission to %s %s", action, path)
	}
	return fmt.Errorf("could not %s %s in Vault; check Vault status and administrator permissions", action, path)
}

func (v vaultMCMAdmin) ensure(ctx context.Context, path string, values map[string]any) error {
	existing, err := v.read(ctx, path)
	if err != nil || existing != nil {
		return err
	}
	_, err = v.write(ctx, path, values)
	return err
}

func (c cluster) prepareVaultMCM(ctx context.Context, token, domain string, progress func(string)) error {
	admin := vaultMCMAdmin{cluster: c, token: token}
	serviceAccount, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "get", "deployment", mcmFullName+"-api", "--ignore-not-found", "-o", "jsonpath={.spec.template.spec.serviceAccountName}")
	if err != nil {
		return err
	}
	account := strings.TrimSpace(string(serviceAccount))
	if account == "" {
		account = "connection-manager-api"
	}
	progress("Preparing Vault Kubernetes authentication for the MCM service account")
	if err := admin.ensureVaultMCMAuthorization(ctx, account); err != nil {
		return err
	}
	progress("Preparing Vault KV v1 and PKI mounts")
	if err := admin.ensureVaultMCMMounts(ctx); err != nil {
		return err
	}
	progress("Preparing the Hub PKI issuers and domain-scoped certificate roles")
	return admin.ensureVaultMCMPKI(ctx, domain)
}

func (v vaultMCMAdmin) ensureVaultMCMAuthorization(ctx context.Context, account string) error {
	out, err := v.cli(ctx, nil, "auth", "list", "-format=json")
	if err != nil {
		return vaultAdminError("list", "authentication methods", err)
	}
	var mounts map[string]struct{ Type string }
	if err := json.Unmarshal(out, &mounts); err != nil {
		return errors.New("could not read Vault authentication mounts")
	}
	if item, exists := mounts["kubernetes/"]; exists {
		if item.Type != "kubernetes" {
			return errors.New("Vault already uses the kubernetes auth path for another method")
		}
	} else if _, err := v.write(ctx, "sys/auth/kubernetes", map[string]any{"type": "kubernetes"}); err != nil {
		return err
	}
	if err := v.ensure(ctx, "auth/kubernetes/config", map[string]any{"kubernetes_host": "https://kubernetes.default.svc:443"}); err != nil {
		return err
	}
	if err := v.ensureVaultMCMPolicy(ctx); err != nil {
		return err
	}
	rolePath := "auth/kubernetes/role/mcm"
	role, err := v.read(ctx, rolePath)
	if err != nil {
		return err
	}
	if role != nil {
		for key, wanted := range map[string]string{"bound_service_account_names": account, "bound_service_account_namespaces": mcmNamespace, "token_policies": vaultMCMPolicyName} {
			values, _ := role[key].([]any)
			if len(values) != 1 || values[0] != wanted {
				return errors.New("Vault already has a differently configured mcm role; configure the existing role manually")
			}
		}
		return nil
	}
	_, err = v.write(ctx, rolePath, map[string]any{
		"bound_service_account_names": []string{account}, "bound_service_account_namespaces": []string{mcmNamespace},
		"token_policies": []string{vaultMCMPolicyName}, "token_ttl": "1h", "token_max_ttl": "4h",
	})
	return err
}

func (v vaultMCMAdmin) ensureVaultMCMPolicy(ctx context.Context) error {
	path := "sys/policies/acl/" + vaultMCMPolicyName
	policy, err := v.read(ctx, path)
	if err != nil {
		return err
	}
	if policy != nil {
		text, _ := policy["policy"].(string)
		switch strings.TrimSpace(text) {
		case strings.TrimSpace(vaultMCMPolicy):
			return nil
		case strings.TrimSpace(previousVaultMCMPolicy):
		default:
			return errors.New("Vault already has a different rasul-mcm policy; configure the existing role manually")
		}
	}
	_, err = v.write(ctx, path, map[string]any{"policy": vaultMCMPolicy})
	return err
}

func (v vaultMCMAdmin) ensureVaultMCMMounts(ctx context.Context) error {
	out, err := v.cli(ctx, nil, "secrets", "list", "-format=json")
	if err != nil {
		return vaultAdminError("list", "secrets engines", err)
	}
	var mounts map[string]struct {
		Type    string
		Options map[string]string
	}
	if err := json.Unmarshal(out, &mounts); err != nil {
		return errors.New("could not read Vault secrets engines")
	}
	for _, name := range []string{"secrets", "secret", "pki", "pki_int"} {
		kind := "pki"
		values := map[string]any{"type": kind, "config": map[string]string{"max_lease_ttl": "43800h"}}
		if name == "secrets" || name == "secret" {
			kind = "kv"
			values = map[string]any{"type": kind, "options": map[string]string{"version": "1"}}
		}
		if item, exists := mounts[name+"/"]; exists {
			if item.Type != kind || (kind == "kv" && item.Options["version"] == "2") {
				return fmt.Errorf("Vault already has an incompatible secrets engine at %s", name)
			}
			continue
		}
		if _, err := v.write(ctx, "sys/mounts/"+name, values); err != nil {
			return err
		}
	}
	return nil
}

func (v vaultMCMAdmin) ensureVaultMCMPKI(ctx context.Context, domain string) error {
	root, err := v.hasDefaultIssuer(ctx, "pki")
	if err != nil {
		return err
	}
	if !root {
		if _, err := v.write(ctx, "pki/root/generate/internal", map[string]any{
			"common_name": "Mojaloop Hub CA for " + domain, "ttl": "43800h", "key_type": "rsa", "key_bits": 3072,
		}); err != nil {
			return err
		}
	}
	intermediate, err := v.hasDefaultIssuer(ctx, "pki_int")
	if err != nil {
		return err
	}
	if !intermediate {
		if err := v.createVaultMCMIntermediate(ctx, domain); err != nil {
			return err
		}
	}
	for _, path := range []string{"pki/roles/server-role", "pki/roles/client-role", "pki_int/roles/client-role"} {
		server := strings.HasSuffix(path, "/server-role")
		parameters := map[string]any{
			"allowed_domains": []string{domain}, "allow_bare_domains": true, "allow_subdomains": true,
			"allow_localhost": false, "allow_ip_sans": false, "allow_wildcard_certificates": false,
			"server_flag": server, "client_flag": !server, "ttl": "720h", "max_ttl": "2160h", "key_type": "any",
		}
		if server {
			parameters["key_type"] = "rsa"
			parameters["key_bits"] = 3072
		}
		if err := v.ensure(ctx, path, parameters); err != nil {
			return err
		}
	}
	return nil
}

func (v vaultMCMAdmin) hasDefaultIssuer(ctx context.Context, mount string) (bool, error) {
	path := mount + "/issuers"
	out, err := v.cli(ctx, nil, "list", "-format=json", path)
	if err != nil {
		if strings.Contains(err.Error(), "No value found") || strings.Contains(err.Error(), "Code: 404") {
			return false, nil
		}
		return false, vaultAdminError("list", path, err)
	}
	var issuers []string
	if err := json.Unmarshal(out, &issuers); err != nil {
		return false, errors.New("Vault returned an unreadable list of PKI issuers")
	}
	if len(issuers) == 0 {
		return false, nil
	}
	issuer, err := v.read(ctx, mount+"/issuer/default")
	if err != nil || issuer == nil {
		return false, fmt.Errorf("choose a default issuer for the existing %s mount in Vault", mount)
	}
	return true, nil
}

func (v vaultMCMAdmin) createVaultMCMIntermediate(ctx context.Context, domain string) error {
	out, err := v.write(ctx, "pki_int/intermediate/generate/internal", map[string]any{
		"common_name": "Mojaloop DFSP CA for " + domain, "key_type": "rsa", "key_bits": 3072,
	})
	if err != nil {
		return err
	}
	var request struct{ Data struct{ CSR string } }
	if err := json.Unmarshal(out, &request); err != nil || request.Data.CSR == "" {
		return errors.New("Vault did not return an intermediate certificate request")
	}
	out, err = v.write(ctx, "pki/root/sign-intermediate", map[string]any{
		"csr": request.Data.CSR, "format": "pem_bundle", "ttl": "26280h", "max_path_length": 0,
	})
	if err != nil {
		return err
	}
	var response struct{ Data struct{ Certificate string } }
	if err := json.Unmarshal(out, &response); err != nil || response.Data.Certificate == "" {
		return errors.New("Vault did not return a signed intermediate certificate")
	}
	_, err = v.write(ctx, "pki_int/intermediate/set-signed", map[string]any{"certificate": response.Data.Certificate})
	return err
}
