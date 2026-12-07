package mojaloop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type dfspAdapterSettings struct {
	DFSP             string   `json:"dfsp"`
	BackendURL       string   `json:"backendURL"`
	BackendNamespace string   `json:"backendNamespace"`
	HealthPath       string   `json:"healthPath"`
	ALS              string   `json:"als"`
	Quotes           string   `json:"quotes"`
	Transfers        string   `json:"transfers"`
	Transactions     string   `json:"transactions"`
	CallbackHost     string   `json:"callbackHost"`
	CallbackSources  []string `json:"callbackSources"`
	MutualTLS        bool     `json:"mutualTLS"`
	Monitoring       bool     `json:"monitoring,omitempty"`
	clientTLSHash    string
}

func (s dfspAdapterSettings) ClientTLSHash() string { return s.clientTLSHash }

type dfspDeployRequest struct {
	dfspAdapterSettings
	GatewayURL   string `json:"gatewayURL"`
	GrafanaURL   string `json:"grafanaURL"`
	CallbackCert string `json:"callbackCert"`
	CallbackKey  string `json:"callbackKey"`
	HubCA        string `json:"hubCA"`
	ClientCert   string `json:"clientCert"`
	ClientKey    string `json:"clientKey"`
}

const dfspOperatorNamespace = "rasul-dfsp-adapter"

const dfspCallbackProxy = `
const http = require('node:http');
http.createServer((req, res) => {
  const health = req.method === 'GET' && req.url === '/health';
  const upstream = http.request({
    host: '127.0.0.1', port: health ? 4001 : 4000,
    path: health ? '/' : req.url, method: req.method, headers: req.headers,
    signal: AbortSignal.timeout(30000)
  }, response => {
    res.writeHead(response.statusCode, response.headers);
    response.pipe(res);
  });
  upstream.on('error', () => {
    if (!res.headersSent) res.writeHead(502);
    res.end();
  });
  res.on('close', () => upstream.destroy());
  req.pipe(upstream);
}).listen(4081);`

const dfspHubProbe = realAdapterDNSCheck + `
const fs = require('node:fs');
const tls = require('node:tls');
const { origins, mutualTLS } = JSON.parse(fs.readFileSync(0, 'utf8'));
const credentials = mutualTLS ? {
  ca: fs.readFileSync('/hub-tls/ca.crt'),
  cert: fs.readFileSync('/hub-tls/tls.crt'),
  key: fs.readFileSync('/hub-tls/tls.key')
} : {};
Promise.all([...new Set(origins)].map(origin => new Promise((resolve, reject) => {
  const url = new URL(origin);
  const socket = tls.connect({
    ...credentials, host: url.hostname, servername: url.hostname,
    port: Number(url.port || 443), lookup
  }, () => {
    socket.end();
    resolve();
  });
  socket.setTimeout(7000, () => socket.destroy(new Error('TLS handshake timed out')));
  socket.on('error', error => reject(new Error(origin + ': ' + (error.code || error.message))));
}))).catch(error => { console.error(error.message); process.exitCode = 1; });`

func (req *dfspDeployRequest) validate() error {
	if !ledgerDFSPID.MatchString(req.DFSP) || !isParticipantID(req.DFSP) {
		return errors.New("enter the exact participant ID from the Hub")
	}
	backend := realAdapterRequest{Mode: "deploy", BackendURL: req.BackendURL, BackendNamespace: req.BackendNamespace, HealthPath: req.HealthPath}
	if err := backend.validate(); err != nil {
		return err
	}
	if req.BackendNamespace == dfspOperatorNamespace {
		return errors.New("select the namespace of the wallet or connector workload")
	}
	req.BackendURL = backend.BackendURL
	if req.GatewayURL != "" {
		if req.ALS != "" || req.Quotes != "" || req.Transfers != "" || req.Transactions != "" {
			return errors.New("enter either a shared Hub gateway or four individual HTTPS addresses")
		}
		req.ALS, req.Quotes, req.Transfers, req.Transactions = req.GatewayURL, req.GatewayURL, req.GatewayURL, req.GatewayURL
	}
	for _, field := range []*string{&req.ALS, &req.Quotes, &req.Transfers, &req.Transactions} {
		origin, err := adapterOrigin(*field, false)
		if err != nil {
			return errors.New("enter the Hub's HTTPS origins for party lookup, quotes, transfers, and transaction requests")
		}
		*field = origin.String()
	}
	req.CallbackHost = strings.ToLower(strings.TrimSpace(req.CallbackHost))
	origin, err := adapterOrigin("https://"+req.CallbackHost, false)
	if err != nil || req.CallbackHost != origin.Hostname() {
		return errors.New("enter the adapter callback DNS hostname without a scheme, port, or path")
	}
	if len(req.CallbackSources) == 0 || len(req.CallbackSources) > 16 {
		return errors.New("enter between 1 and 16 Hub callback source addresses or CIDR ranges")
	}
	for i, raw := range req.CallbackSources {
		raw = strings.TrimSpace(raw)
		if ip, err := netip.ParseAddr(raw); err == nil && ip.Zone() == "" {
			raw = netip.PrefixFrom(ip, ip.BitLen()).String()
		}
		prefix, err := netip.ParsePrefix(raw)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().IsUnspecified() {
			return errors.New("enter specific Hub callback source addresses or CIDR ranges")
		}
		req.CallbackSources[i] = prefix.Masked().String()
	}
	if req.CallbackCert != "" || req.CallbackKey != "" {
		if err := checkDFSPCertPair(req.CallbackCert, req.CallbackKey, req.CallbackHost); err != nil {
			return err
		}
	}
	if req.HubCA != "" || req.ClientCert != "" || req.ClientKey != "" {
		if !req.MutualTLS || !x509.NewCertPool().AppendCertsFromPEM([]byte(req.HubCA)) {
			return errors.New("enable Hub mutual TLS and supply its trusted CA, client certificate and private key")
		}
		if err := checkDFSPCertPair(req.ClientCert, req.ClientKey, ""); err != nil {
			return err
		}
	}
	return nil
}

func checkDFSPCertPair(cert, key, host string) error {
	pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
	if err != nil {
		return errors.New("provide a matching PEM certificate and private key")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || time.Now().Before(leaf.NotBefore) || time.Now().After(leaf.NotAfter) {
		return errors.New("provide a certificate that is currently valid")
	}
	if host != "" && leaf.VerifyHostname(host) != nil {
		return errors.New("the callback certificate must cover the configured hostname")
	}
	return nil
}

func (d *dashboard) dfspSettings() (dfspAdapterSettings, error) {
	var settings dfspAdapterSettings
	raw, err := os.ReadFile(d.dfspSettingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	err = json.Unmarshal(raw, &settings)
	return settings, err
}

func (d *dashboard) dfspSettingsPath() string {
	return filepath.Join(filepath.Dir(d.roleFile), "dfsp-adapter.json")
}

func (d *dashboard) dfspRoutes(static fs.FS) *http.ServeMux {
	mux := http.NewServeMux()
	serveDashboardAssets(mux, static, "dfsp-operator.html", "dfsp-operator.js")
	mux.Handle("GET /monitoring.js", http.FileServerFS(static))
	d.registerMonitoringRoutes(mux)
	mux.HandleFunc("GET /api/forwards", d.forwardStatus)
	mux.HandleFunc("POST /api/forwards/{id}", d.changeForward)
	mux.HandleFunc("GET /api/operation", d.operation)
	mux.HandleFunc("GET /api/dfsp-operator", d.dfspStatus)
	mux.HandleFunc("POST /api/dfsp-operator/deploy", d.deployDFSP)
	mux.HandleFunc("POST /api/dfsp-operator/stop", d.stopDFSP)
	mux.HandleFunc("GET /api/dfsp-operator/signing-key", d.dfspPublicKey)
	return mux
}

type dfspDeployment struct {
	Metadata struct{ Labels map[string]string }
	Spec     struct{ Replicas int }
	Status   struct{ ReadyReplicas int }
}

func (c cluster) dfspDeployment(ctx context.Context, participant string) (dfspDeployment, error) {
	var deployment dfspDeployment
	owned, err := c.managedNamespace(ctx, participant, dfspOperatorNamespace)
	if !owned || err != nil {
		return deployment, err
	}
	out, err := c.kubectl(ctx, nil, "-n", dfspOperatorNamespace, "get", "deployment", "scheme-adapter", "--ignore-not-found", "-o", "json")
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return deployment, err
	}
	if err := json.Unmarshal(out, &deployment); err != nil {
		return deployment, err
	}
	if deployment.Metadata.Labels[managedLabel] != participant || deployment.Metadata.Labels[adapterBackendLabel] != "real" {
		return dfspDeployment{}, errors.New("the adapter deployment is owned by another application")
	}
	return deployment, nil
}

func (d *dashboard) dfspStatus(w http.ResponseWriter, r *http.Request) {
	settings, err := d.dfspSettings()
	state := "Not deployed"
	if err == nil && settings.DFSP != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		deployment, checkErr := d.dfsp.dfspDeployment(ctx, settings.DFSP)
		switch {
		case checkErr != nil:
			state = "Cluster status unavailable"
		case deployment.Metadata.Labels == nil:
			state = "Not deployed"
		case deployment.Spec.Replicas == 0:
			state = "Stopped"
		case deployment.Status.ReadyReplicas == 0:
			state = "Starting or unhealthy"
		default:
			state = "Ready locally"
		}
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read the saved DFSP configuration"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": settings, "state": state, "setupIssue": d.dfspSetupUnavailable, "grafanaURL": d.monitoringURL()})
}

func (d *dashboard) deployDFSP(w http.ResponseWriter, r *http.Request) {
	var req dfspDeployRequest
	if !decodeBoundedRequest(w, r, &req, 256<<10) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid adapter settings or certificate files too large"})
		return
	}
	if err := req.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	address, err := d.validateMonitoringOrigin(req.GrafanaURL, d.environment())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.GrafanaURL = address
	if d.dfspBootstrap == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": d.dfspSetupUnavailable})
		return
	}
	d.startOperation(w, "dfsp-deploy", req.DFSP, "Preparing the DFSP server", func(ctx context.Context, progress func(string)) error {
		return d.applyDFSP(ctx, req, progress)
	})
}

func (d *dashboard) applyDFSP(ctx context.Context, req dfspDeployRequest, progress func(string)) error {
	old, err := d.dfspSettings()
	if err != nil {
		return err
	}
	if old.DFSP != "" && old.DFSP != req.DFSP {
		return errors.New("this server is configured for " + old.DFSP)
	}
	if req.CallbackCert == "" && old.CallbackHost != req.CallbackHost {
		return errors.New("upload the TLS certificate and private key for the new callback hostname")
	}
	c := d.dfsp
	if err := d.dfspBootstrap.prepareCluster(ctx, progress, req.Monitoring); err != nil {
		return err
	}
	if req.BackendNamespace != "" {
		active, err := c.checkAdapterBackendNamespace(ctx, req.BackendNamespace)
		if err != nil {
			return err
		}
		if !active {
			return errors.New(missingAdapterBackendNamespace(req.BackendNamespace))
		}
	}
	if err := c.ensureNamespace(ctx, req.DFSP, dfspOperatorNamespace); err != nil {
		return err
	}
	if _, err := c.dfspDeployment(ctx, req.DFSP); err != nil {
		return err
	}
	progress("Preparing the callback TLS certificate and adapter signing key")
	if err := c.prepareDFSPTLS(ctx, "rasul-dfsp-callback-tls", req.CallbackCert, req.CallbackKey, "", req.CallbackHost); err != nil {
		return err
	}
	if req.MutualTLS {
		if err := c.prepareDFSPTLS(ctx, "rasul-hub-client-tls", req.ClientCert, req.ClientKey, req.HubCA, ""); err != nil {
			return err
		}
		secret, err := c.readDFSPSecret(ctx, "rasul-hub-client-tls")
		if err != nil {
			return err
		}
		material := append(bytes.Clone(secret["tls.crt"]), secret["ca.crt"]...)
		req.clientTLSHash = fmt.Sprintf("%x", sha256.Sum256(material))
	}
	if err := c.ensureDFSPSigningKey(ctx, dfspOperatorNamespace); err != nil {
		return err
	}
	adapter := realAdapterRequest{DFSP: req.DFSP, BackendURL: req.BackendURL, BackendNamespace: req.BackendNamespace}
	manifest, err := renderRealAdapter(adapter, dfspOperatorNamespace, "kube-system", req.ALS, req.Quotes, req.Transfers, req.Transactions, &req.dfspAdapterSettings)
	if err != nil {
		return err
	}
	progress("Waiting for Traefik and validating the adapter resources")
	if err := c.waitForDFSPIngress(ctx); err != nil {
		return err
	}
	args := []string{"-n", dfspOperatorNamespace, "apply", "--server-side", "--field-manager=rasul-dfsp-operator", "-f", "-", "-o", "name"}
	if _, err := c.kubectl(ctx, manifest, append(slices.Clone(args), "--dry-run=server")...); err != nil {
		return fmt.Errorf("validate adapter resources: %w", err)
	}
	if err := writeSettings(d.dfspSettingsPath(), req.dfspAdapterSettings); err != nil {
		return err
	}
	progress("Deploying the SDK Scheme Adapter and its persistent Redis cache")
	if _, err := c.kubectl(ctx, manifest, args...); err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, nil, "-n", dfspOperatorNamespace, "scale", "deployment/scheme-adapter", "--replicas=1"); err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, nil, "-n", dfspOperatorNamespace, "rollout", "status", "deployment/scheme-adapter", "--timeout=4m", "--request-timeout=250s"); err != nil {
		return err
	}
	progress("Checking the wallet or connector health endpoint from the adapter")
	if err := c.probeRealAdapter(ctx, dfspOperatorNamespace, "scheme-adapter", "scheme-adapter", req.BackendURL, req.HealthPath); err != nil {
		return err
	}
	progress("Checking TLS connectivity to the Hub's FSPIOP gateways from the adapter")
	probeCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	input, err := json.Marshal(map[string]any{"origins": []string{req.ALS, req.Quotes, req.Transfers, req.Transactions}, "mutualTLS": req.MutualTLS})
	if err != nil {
		cancel()
		return err
	}
	_, err = c.kubectl(probeCtx, input, "-n", dfspOperatorNamespace, "exec", "-i", "deployment/scheme-adapter",
		"--container", "scheme-adapter", "--", "node", "-e", dfspHubProbe)
	cancel()
	if err != nil {
		return fmt.Errorf("check Hub FSPIOP TLS: %w", err)
	}
	progress("Adapter is ready locally. Verify https://" + req.CallbackHost + "/health from Hub AMDTK before registering callbacks.")
	if req.Monitoring {
		progress("Preparing DFSP monitoring and Grafana")
		if err := c.setupMonitoring(ctx, dfspMonitoring, progress); err != nil {
			return fmt.Errorf("configure DFSP monitoring: %w", err)
		}
		if err := d.configureGrafanaForward(ctx, req.GrafanaURL); err != nil {
			return err
		}
	}
	return nil
}

func (c cluster) waitForDFSPIngress(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	for {
		out, err := c.kubectl(ctx, nil, "-n", "kube-system", "get", "deployment/traefik", "--ignore-not-found", "-o", "name")
		if err != nil {
			return fmt.Errorf("find local Traefik: %w", err)
		}
		if len(bytes.TrimSpace(out)) > 0 {
			break
		}
		select {
		case <-ctx.Done():
			return errors.New("Traefik did not appear in kube-system")
		case <-time.After(2 * time.Second):
		}
	}
	_, err := c.kubectl(ctx, nil, "-n", "kube-system", "rollout", "status", "deployment/traefik", "--timeout=4m", "--request-timeout=250s")
	if err != nil {
		return fmt.Errorf("wait for local Traefik: %w", err)
	}
	return nil
}

func (c cluster) prepareDFSPTLS(ctx context.Context, name, cert, key, ca, host string) error {
	if cert == "" {
		secret, err := c.readDFSPSecret(ctx, name)
		if err != nil {
			return err
		}
		if host == "" && !x509.NewCertPool().AppendCertsFromPEM(secret["ca.crt"]) {
			return errors.New("upload a trusted Hub CA for mutual TLS")
		}
		return checkDFSPCertPair(string(secret["tls.crt"]), string(secret["tls.key"]), host)
	}
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/tls",
		"metadata": map[string]string{"name": name},
		"data":     map[string][]byte{"tls.crt": []byte(cert), "tls.key": []byte(key), "ca.crt": []byte(ca)},
	})
	if err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, raw, "-n", dfspOperatorNamespace, "apply", "--server-side", "--field-manager=rasul-dfsp-operator", "-f", "-", "-o", "name"); err != nil {
		return errors.New("could not save the adapter TLS secret " + name)
	}
	return nil
}

func (c cluster) readDFSPSecret(ctx context.Context, name string) (map[string][]byte, error) {
	raw, err := c.kubectl(ctx, nil, "-n", dfspOperatorNamespace, "get", "secret", name, "-o", "json")
	var secret struct{ Data map[string][]byte }
	if err != nil || json.Unmarshal(raw, &secret) != nil {
		return nil, errors.New("could not read the adapter secret " + name)
	}
	return secret.Data, nil
}

func (d *dashboard) stopDFSP(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop request"})
		return
	}
	settings, err := d.dfspSettings()
	if err != nil || settings.DFSP == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "deploy the adapter first"})
		return
	}
	d.startOperation(w, "dfsp-stop", settings.DFSP, "Stopping the adapter", func(ctx context.Context, _ func(string)) error {
		deployment, err := d.dfsp.dfspDeployment(ctx, settings.DFSP)
		if err != nil || deployment.Metadata.Labels == nil {
			return err
		}
		_, err = d.dfsp.kubectl(ctx, nil, "-n", dfspOperatorNamespace, "scale", "deployment/scheme-adapter", "--replicas=0")
		return err
	})
}

func (d *dashboard) dfspPublicKey(w http.ResponseWriter, r *http.Request) {
	settings, err := d.dfspSettings()
	if err != nil || settings.DFSP == "" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	owned, err := d.dfsp.managedNamespace(ctx, settings.DFSP, dfspOperatorNamespace)
	if err != nil || !owned {
		http.NotFound(w, r)
		return
	}
	secret, err := d.dfsp.readDFSPSecret(ctx, "dfsp-jws")
	block, _ := pem.Decode(secret["private.key"])
	if err != nil || block == nil {
		http.NotFound(w, r)
		return
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		http.Error(w, "invalid adapter signing key", http.StatusInternalServerError)
		return
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		http.Error(w, "could not encode public key", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="dfsp-jws-public.pem"`)
	_ = pem.Encode(w, &pem.Block{Type: "PUBLIC KEY", Bytes: der})
}
