package mojaloop

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	vaultNamespace = "vault"
	vaultChart     = "vault"
	vaultVersion   = "0.34.1"
	vaultRepo      = "https://helm.releases.hashicorp.com"
	vaultCAMount   = "/var/run/rasul/vault-ca"
	vaultPodName   = "vault-0"
	vaultContainer = "vault"
)

var vaultName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
var vaultTLSDisable = regexp.MustCompile(`(?m)^\s*tls_disable\s*=\s*([^ \t\r\n#]+)`)
var vaultTLSCert = regexp.MustCompile(`(?m)^\s*tls_cert_file\s*=\s*"[^"\r\n]+"`)
var vaultTLSKey = regexp.MustCompile(`(?m)^\s*tls_key_file\s*=\s*"[^"\r\n]+"`)

type vaultSettings struct {
	Address         string `json:"address"`
	AuthMount       string `json:"authMount"`
	AuthRole        string `json:"authRole"`
	PKI             string `json:"pki"`
	IntermediatePKI string `json:"intermediatePKI"`
	KV              string `json:"kv"`
	ServerRole      string `json:"serverRole"`
	ClientRole      string `json:"clientRole"`
	CASecret        string `json:"caSecret"`
}

func defaultVaultSettings() vaultSettings {
	return vaultSettings{
		Address: "https://" + vaultK3sDNS + ":8200", AuthMount: "kubernetes",
		AuthRole: "mcm", PKI: "pki", IntermediatePKI: "pki_int", KV: "secrets",
		ServerRole: "server-role", ClientRole: "client-role",
	}
}

func normalizeVaultAddress(raw string) (string, error) {
	origin, err := parsePublicOrigin(strings.TrimSpace(raw))
	if err != nil || origin.url == "" {
		return "", errors.New("enter the Vault HTTPS address without a path, credentials, or query")
	}
	u, err := url.Parse(origin.url)
	if err != nil || (net.ParseIP(u.Hostname()) == nil && !dnsSubdomain(u.Hostname())) {
		return "", errors.New("enter a valid Vault DNS name or IP address")
	}
	return origin.url, nil
}

func dnsSubdomain(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel(label, 63) {
			return false
		}
	}
	return true
}

func (cfg vaultSettings) validate() (vaultSettings, error) {
	address, err := normalizeVaultAddress(cfg.Address)
	if err != nil {
		return cfg, err
	}
	cfg.Address = address
	for _, name := range []string{cfg.AuthMount, cfg.AuthRole, cfg.PKI, cfg.IntermediatePKI, cfg.KV, cfg.ServerRole, cfg.ClientRole} {
		if !vaultName.MatchString(name) {
			return cfg, errors.New("Vault mount and role names must use letters, digits, underscores, or hyphens")
		}
	}
	if cfg.CASecret != "" && !dnsSubdomain(cfg.CASecret) {
		return cfg, errors.New("enter a valid Kubernetes Secret name for the Vault TLS CA")
	}
	return cfg, nil
}

func (cfg vaultSettings) env() []string {
	return []string{
		"VAULT_ENDPOINT=" + cfg.Address,
		"VAULT_AUTH_METHOD=K8S",
		"VAULT_K8S_TOKEN_FILE=/var/run/secrets/kubernetes.io/serviceaccount/token",
		"VAULT_K8S_AUTH_MOUNT_POINT=" + cfg.AuthMount,
		"VAULT_K8S_ROLE=" + cfg.AuthRole,
		"VAULT_MOUNT_PKI=" + cfg.PKI,
		"VAULT_MOUNT_INTERMEDIATE_PKI=" + cfg.IntermediatePKI,
		"VAULT_MOUNT_KV=" + cfg.KV,
		"VAULT_PKI_SERVER_ROLE=" + cfg.ServerRole,
		"VAULT_PKI_CLIENT_ROLE=" + cfg.ClientRole,
	}
}

func (cfg vaultSettings) helmArgs() []string {
	args := []string{"--set", "api.vault.auth.k8s.enabled=true", "--set-string", strings.Join([]string{
		"api.vault.endpoint=" + cfg.Address,
		"api.vault.auth.k8s.mountPoint=" + cfg.AuthMount,
		"api.vault.auth.k8s.role=" + cfg.AuthRole,
		"api.vault.auth.k8s.token=/var/run/secrets/kubernetes.io/serviceaccount/token",
		"api.vault.mounts.pki=" + cfg.PKI,
		"api.vault.mounts.intermediatePki=" + cfg.IntermediatePKI,
		"api.vault.mounts.kv=" + cfg.KV,
		"api.vault.pkiServerRole=" + cfg.ServerRole,
		"api.vault.pkiClientRole=" + cfg.ClientRole,
	}, ",")}
	if cfg.CASecret != "" {
		args = append(args, "--set-string", "api.env.NODE_EXTRA_CA_CERTS="+vaultCAMount+"/ca.crt")
	}
	return args
}

func addMCMVaultCAMount(template []byte, secret string) ([]byte, error) {
	source := string(template)
	const mount = "          volumeMounts:\n"
	const volume = "      volumes:\n"
	if strings.Count(source, mount) != 1 || strings.Count(source, volume) != 1 {
		return nil, errors.New("the API volume template does not match the pinned Connection Manager chart")
	}
	source = strings.Replace(source, mount, mount+"          - name: rasul-vault-ca\n            readOnly: true\n            mountPath: "+vaultCAMount+"\n", 1)
	source = strings.Replace(source, volume, volume+"        - name: rasul-vault-ca\n          secret:\n            secretName: "+fmt.Sprintf("%q", secret)+"\n            items:\n            - key: ca.crt\n              path: ca.crt\n", 1)
	return []byte(source), nil
}

func readVaultSettings(path string) (vaultSettings, error) {
	var cfg vaultSettings
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	return cfg.validate()
}

type vaultHealth struct {
	Initialized *bool `json:"initialized"`
	Sealed      *bool `json:"sealed"`
	Standby     bool  `json:"standby"`
	Progress    int   `json:"progress"`
	Threshold   int   `json:"t"`
}

func (v vaultHealth) state() string {
	if v.Initialized == nil || v.Sealed == nil {
		return "Unknown"
	}
	if !*v.Initialized {
		return "Needs initialization"
	}
	if *v.Sealed {
		return "Sealed"
	}
	if v.Standby {
		return "Unsealed standby"
	}
	return "Unsealed"
}

func (c cluster) vaultCABundle(ctx context.Context, secret string) ([]byte, error) {
	raw, err := c.kubectl(ctx, nil, "--namespace", mcmNamespace, "get", "secret", secret, "-o", `jsonpath={.data.ca\.crt}`)
	if err != nil {
		return nil, fmt.Errorf("read the Vault CA Secret in %s: %w", mcmNamespace, err)
	}
	pem, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, errors.New("the Vault CA Secret must contain a PEM certificate bundle in ca.crt")
	}
	return pem, nil
}

func (c cluster) checkVault(ctx context.Context, address, caSecret string) (vaultHealth, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u, err := url.Parse(address)
	if err != nil {
		return vaultHealth{}, err
	}
	host := u.Hostname()
	var health vaultHealth
	var roots *x509.CertPool
	var bundle []byte
	if caSecret != "" {
		bundle, err = c.vaultCABundle(ctx, caSecret)
		if err != nil {
			return health, err
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(bundle) {
			return health, errors.New("the Vault CA Secret must contain a PEM certificate bundle in ca.crt")
		}
	}
	if host == "vault.vault.svc" || host == "vault.vault.svc.cluster.local" ||
		host == "vault-active.vault.svc" || host == "vault-active.vault.svc.cluster.local" {
		args := []string{"--namespace", vaultNamespace, "exec"}
		useBundle := ""
		if len(bundle) != 0 {
			args = append(args, "-i")
			useBundle = "yes"
		}
		const statusScript = `export VAULT_ADDR="$1" VAULT_SKIP_VERIFY=false
if [ -n "$2" ]; then
  caFile="$(mktemp)" || exit 1
  trap 'rm -f "$caFile"' EXIT
  cat > "$caFile" || exit 1
  export VAULT_CACERT="$caFile"
fi
vault status -format=json
code=$?
[ "$code" -eq 0 ] || [ "$code" -eq 2 ]`
		out, err := c.kubectl(ctx, bundle, append(args, vaultPodName, "--container", vaultContainer, "--", "sh", "-c",
			statusScript, "vault-status", address, useBundle)...)
		if err != nil {
			if state := c.vaultPodStartup(ctx); state != "" {
				return health, errors.New(state)
			}
			return health, fmt.Errorf("check Vault from its Kubernetes pod: %w", err)
		}
		if err := json.Unmarshal(out, &health); err != nil || health.Initialized == nil || health.Sealed == nil {
			return health, errors.New("Vault CLI did not return its initialization and seal status")
		}
		return health, nil
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true}
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/v1/sys/health", nil)
	if err != nil {
		return health, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return health, fmt.Errorf("connect to Vault over HTTPS: %w", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&health); err != nil || health.Initialized == nil || health.Sealed == nil {
		return health, fmt.Errorf("Vault health endpoint did not return its status (HTTP %d)", resp.StatusCode)
	}
	return health, nil
}

func (d *dashboard) vaultConfiguration(w http.ResponseWriter, r *http.Request) {
	settings := d.vaultConfigurationSnapshot()
	if settings.CASecret == "" && settings.Address == defaultVaultSettings().Address && d.cluster.run != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		out, err := d.cluster.kubectl(ctx, nil, "--namespace", mcmNamespace, "get", "secret", mcmVaultTrustSecret, "--ignore-not-found", "-o", "name")
		if err == nil && strings.TrimSpace(string(out)) == "secret/"+mcmVaultTrustSecret {
			settings.CASecret = mcmVaultTrustSecret
		}
	}
	writeJSON(w, http.StatusOK, settings)
}

func (d *dashboard) vaultConfigurationSnapshot() vaultSettings {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.vaultSettings.Address == "" {
		return defaultVaultSettings()
	}
	return d.vaultSettings
}

func (d *dashboard) vaultHealthCheck(w http.ResponseWriter, r *http.Request) {
	var req struct{ Address, CASecret string }
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Vault health check"})
		return
	}
	address, err := normalizeVaultAddress(req.Address)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.CASecret != "" && !dnsSubdomain(req.CASecret) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Vault CA Secret name"})
		return
	}
	health, err := d.cluster.checkVault(r.Context(), address, req.CASecret)
	if err != nil {
		// The probe completed and its result is useful even when Vault is unreachable.
		writeJSON(w, http.StatusOK, map[string]string{"state": "Unavailable", "detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": health.state()})
}

func (d *dashboard) connectMCMVault(w http.ResponseWriter, r *http.Request) {
	var cfg vaultSettings
	if !decodeRequest(w, r, &cfg) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Vault configuration"})
		return
	}
	cfg, err := cfg.validate()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.vaultFile == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Vault configuration storage is unavailable"})
		return
	}
	d.startOperation(w, "vault-connect", "", "Checking Vault readiness", func(ctx context.Context, progress func(string)) error {
		health, err := d.cluster.checkVault(ctx, cfg.Address, cfg.CASecret)
		if err != nil {
			return err
		}
		if health.state() != "Unsealed" && health.state() != "Unsealed standby" {
			return fmt.Errorf("Vault must be initialized and unsealed before connecting MCM (status: %s)", health.state())
		}
		return d.connectConfiguredMCM(ctx, cfg, progress)
	})
}

func (d *dashboard) connectConfiguredMCM(ctx context.Context, cfg vaultSettings, progress func(string)) error {
	services, err := d.cluster.serviceNames(ctx, mcmNamespace, mcmFullName+"-api", mcmLegacySvc)
	if err != nil {
		return err
	}
	if services[mcmLegacySvc] && !services[mcmFullName+"-api"] {
		return errors.New("the existing legacy MCM release needs its Vault configuration updated through its deployment values")
	}
	if services[mcmFullName+"-api"] {
		if err := d.cluster.applyMCMVault(ctx, cfg, progress); err != nil {
			return err
		}
		progress("Connection Manager responds with the configured Vault endpoint")
	} else {
		progress("Saving Vault settings for the next Connection Manager installation")
	}
	if err := writeSettings(d.vaultFile, cfg); err != nil {
		return fmt.Errorf("save Vault connection settings: %w", err)
	}
	d.mu.Lock()
	d.vaultSettings = cfg
	d.mu.Unlock()
	return nil
}

func (c cluster) applyMCMVault(ctx context.Context, cfg vaultSettings, progress func(string)) error {
	deployment := "deployment/" + mcmFullName + "-api"
	args := []string{"--namespace", mcmNamespace}
	progress("Updating Vault settings on the Connection Manager API deployment")
	if _, err := c.kubectl(ctx, nil, append(args, cfg.deploymentArgs(deployment)...)...); err != nil {
		return fmt.Errorf("configure MCM Vault settings: %w", err)
	}
	progress("Waiting for the Connection Manager API rollout")
	if _, err := c.kubectl(ctx, nil, append(args, "rollout", "status", deployment, "--timeout=2m", "--request-timeout=130s")...); err != nil {
		return fmt.Errorf("wait for the MCM API rollout: %w", err)
	}
	progress("Checking the Connection Manager API after Vault configuration")
	wait, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		_, err := c.kubectl(wait, nil, append(args, "exec", deployment, "--container", "connection-manager-api", "--",
			"node", "-e", `Promise.all(['/api/dfsps','/api/dfsps/endpoints/unprocessed'].map(async path=>{const r=await fetch('http://127.0.0.1:3001'+path,{signal:AbortSignal.timeout(3000)});if(r.status===401||r.status===403)return;if(!r.ok||!Array.isArray(await r.json()))process.exitCode=1})).catch(()=>{process.exitCode=1})`)...)
		if err == nil {
			return nil
		}
		select {
		case <-wait.Done():
			return errors.New("MCM did not respond after the rollout; check the API pod logs for a Vault Kubernetes auth, policy, or PKI error")
		case <-time.After(2 * time.Second):
		}
	}
}

func (cfg vaultSettings) deploymentArgs(deployment string) []string {
	if cfg.CASecret == "" {
		return append([]string{"set", "env", deployment, "--containers=connection-manager-api"}, cfg.env()...)
	}
	type object = map[string]any
	env := []object{{"name": "NODE_EXTRA_CA_CERTS", "value": vaultCAMount + "/ca.crt", "valueFrom": nil}}
	for _, setting := range cfg.env() {
		name, value, _ := strings.Cut(setting, "=")
		env = append(env, object{"name": name, "value": value, "valueFrom": nil})
	}
	container := object{"name": "connection-manager-api", "env": env,
		"volumeMounts": []object{{"name": "rasul-vault-ca", "mountPath": vaultCAMount, "readOnly": true}},
	}
	volume := object{"name": "rasul-vault-ca", "secret": object{
		"secretName": cfg.CASecret, "items": []object{{"key": "ca.crt", "path": "ca.crt"}},
	}}
	pod := object{"containers": []object{container}, "volumes": []object{volume}}
	patch, _ := json.Marshal(object{"spec": object{"template": object{"spec": pod}}})
	return []string{"patch", deployment, "--type=strategic", "--patch", string(patch)}
}

func (d *dashboard) installVault(w http.ResponseWriter, r *http.Request) {
	var req struct{ Values string }
	if !decodeBoundedRequest(w, r, &req, 196608) || strings.TrimSpace(req.Values) == "" || len(req.Values) > 65536 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide your Vault HA Helm values (up to 64 KiB)"})
		return
	}
	d.startOperation(w, "vault-install", "", "Checking the Vault Helm release", func(ctx context.Context, progress func(string)) error {
		return d.cluster.setupVault(ctx, req.Values, progress)
	})
}

func (d *dashboard) setupK3sVault(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid K3s Vault setup request"})
		return
	}
	d.startOperation(w, "vault-install", "", "Preparing the single-node K3s Vault setup", func(ctx context.Context, progress func(string)) error {
		if err := d.cluster.installK3sVault(ctx, progress); err != nil {
			return err
		}
		return d.cluster.waitForK3sVaultStatus(ctx, progress)
	})
}

func (c cluster) installK3sVault(ctx context.Context, progress func(string)) error {
	example, err := webFiles.ReadFile("web/vault-k3s.yaml")
	if err != nil {
		return err
	}
	if err := c.ensureVaultK3sTLS(ctx, progress); err != nil {
		return err
	}
	return c.setupVault(ctx, string(example), progress)
}

func (c cluster) waitForK3sVaultStatus(ctx context.Context, progress func(string)) error {
	progress("Waiting for Vault to report its initialization and seal status")
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var lastError error
	for {
		health, err := c.checkVault(wait, defaultVaultSettings().Address, mcmVaultTrustSecret)
		if err == nil {
			progress("Vault status: " + health.state())
			return nil
		}
		if wait.Err() == nil {
			lastError = err
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("Vault resources were installed but the status check timed out: %v", lastError)
		case <-time.After(3 * time.Second):
		}
	}
}

func (c cluster) setupVault(ctx context.Context, values string, progress func(string)) error {
	releases, err := c.releases(ctx, vaultNamespace)
	if err != nil {
		return err
	}
	action := "install"
	for _, item := range releases {
		if item.Name != vaultChart {
			continue
		}
		if item.Status == "failed" && item.Chart == vaultChart+"-"+vaultVersion {
			action = "upgrade"
			break
		}
		if deployed, err := existingRelease(releases, vaultChart, vaultChart); err != nil {
			return err
		} else if deployed {
			progress("Vault release is already installed. Check its initialization and seal status.")
			return nil
		}
	}
	example, _ := webFiles.ReadFile("web/vault-k3s.yaml")
	if strings.TrimSpace(strings.ReplaceAll(values, "\r\n", "\n")) == strings.TrimSpace(strings.ReplaceAll(string(example), "\r\n", "\n")) {
		secret, err := c.readVaultSecret(ctx, vaultNamespace, vaultTLSSecret)
		if err != nil || secret == nil {
			return errors.New("the K3s example needs vault/vault-tls; use Prepare K3s TLS or supply your own listener Secret")
		}
		pair, err := tls.X509KeyPair(secret["tls.crt"], secret["tls.key"])
		if err != nil || !vaultCertificateTrusted(pair, secret["ca.crt"], time.Now()) {
			return errors.New("the Vault listener Secret must have a valid certificate, matching key, and CA bundle for " + vaultK3sDNS)
		}
	}
	dir, err := os.MkdirTemp("", "rasul-vault-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0600); err != nil {
		return err
	}
	progress("Checking the TLS listener in the pinned Vault chart")
	if _, err := c.helm(ctx, "pull", vaultChart, "--repo", vaultRepo, "--version", vaultVersion, "--destination", dir); err != nil {
		return err
	}
	chart := filepath.Join(dir, vaultChart+"-"+vaultVersion+".tgz")
	options := []string{"--namespace", vaultNamespace, "--values", path,
		"--set", "server.enabled=true,server.dev.enabled=false,server.standalone.enabled=false,server.ha.enabled=true,global.tlsDisable=false,server.ingress.enabled=false,server.httproute.enabled=false,server.route.enabled=false,server.hostNetwork=false,server.service.type=ClusterIP,ui.serviceType=ClusterIP,injector.enabled=false"}
	render := append([]string{"template", vaultChart, chart, "--show-only", "templates/server-config-configmap.yaml"}, options...)
	config, err := c.helm(ctx, render...)
	if err != nil || !checkVaultListener(config) {
		return errors.New("Vault Helm values must render a TLS listener with tls_cert_file and tls_key_file, with tls_disable set to 0 or false")
	}
	progress("Applying the pinned Vault chart with HA and internal access")
	args := append([]string{action, vaultChart, chart, "--hide-notes", "--timeout", c.timeout.String()}, options...)
	if action == "install" {
		args = append(args, "--create-namespace")
	}
	if _, err := c.helm(ctx, args...); err != nil {
		return err
	}
	progress("Vault resources installed. Check readiness and complete initialization or unseal through your Vault recovery procedure.")
	return nil
}

func checkVaultListener(config []byte) bool {
	for _, value := range vaultTLSDisable.FindAllSubmatch(config, -1) {
		disable := strings.Trim(string(value[1]), `"`)
		if disable != "0" && disable != "false" {
			return false
		}
	}
	return vaultTLSCert.Match(config) && vaultTLSKey.Match(config)
}
