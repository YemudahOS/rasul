package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const realAdapterConnection = "rasul.mojaloop.io/adapter-connection"

type realAdapterRequest struct {
	DFSP             string `json:"dfsp"`
	Mode             string `json:"mode"`
	CallbackURL      string `json:"callbackURL"`
	BackendURL       string `json:"backendURL"`
	BackendNamespace string `json:"backendNamespace"`
	HealthPath       string `json:"healthPath"`
	Confirmed        bool   `json:"confirmed"`
}

func (c cluster) activeAdapterNamespaces(ctx context.Context, name string) ([]string, error) {
	selector := "status.phase=Active"
	if name != "" {
		selector += ",metadata.name=" + name
	}
	out, err := c.kubectl(ctx, nil, "get", "namespaces", "--field-selector="+selector, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("check Kubernetes namespaces: %w", err)
	}
	var result struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("read Kubernetes namespaces: %w", err)
	}
	names := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		names = append(names, item.Metadata.Name)
	}
	slices.Sort(names)
	return names, nil
}

func (d *dashboard) listAdapterNamespaces(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	names, err := d.configuredCluster().activeAdapterNamespaces(ctx, "")
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, names)
}

func (c cluster) checkAdapterBackendNamespace(ctx context.Context, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	names, err := c.activeAdapterNamespaces(ctx, name)
	return slices.Contains(names, name), err
}

func missingAdapterBackendNamespace(name string) string {
	return fmt.Sprintf("Namespace %q is unavailable. Select the wallet or connector's namespace, or leave it blank for an external backend.", name)
}

func (d *dashboard) connectRealAdapter(w http.ResponseWriter, r *http.Request) {
	var req realAdapterRequest
	if !decodeRequest(w, r, &req) || !req.Confirmed || !ledgerDFSPID.MatchString(req.DFSP) || !isParticipantID(req.DFSP) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select a real DFSP and confirm the staging adapter connection"})
		return
	}
	target := d.configuredCluster()
	if err := req.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.BackendNamespace != "" {
		active, err := target.checkAdapterBackendNamespace(r.Context(), req.BackendNamespace)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if !active {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": missingAdapterBackendNamespace(req.BackendNamespace)})
			return
		}
	}
	d.startOperation(w, "real-adapter", req.DFSP, "Checking the real DFSP adapter configuration", func(ctx context.Context, progress func(string)) error {
		return target.applyRealAdapter(ctx, req, progress)
	})
}

func (req *realAdapterRequest) validate() error {
	health, err := url.ParseRequestURI(req.HealthPath)
	if err != nil || !strings.HasPrefix(health.Path, "/") || strings.HasPrefix(health.Path, "//") ||
		health.Host != "" || health.RawQuery != "" || health.ForceQuery || health.RawPath != "" ||
		strings.ContainsAny(req.HealthPath, "#%\\") {
		return errors.New("enter an HTTP health path such as /health")
	}
	switch req.Mode {
	case "existing":
		origin, err := adapterOrigin(req.CallbackURL, false)
		if err != nil {
			return errors.New("enter the existing adapter's HTTPS origin without a path, such as https://adapter-staging.example.com")
		}
		if req.BackendURL != "" || req.BackendNamespace != "" {
			return errors.New("backend fields are only used when deploying a new adapter")
		}
		req.CallbackURL = origin.String()
	case "deploy":
		origin, err := adapterOrigin(req.BackendURL, true)
		if err != nil {
			return errors.New("enter the backend origin without a path, using HTTPS or a private Kubernetes service address")
		}
		if req.CallbackURL != "" {
			return errors.New("a callback address is only needed when connecting an existing adapter")
		}
		if req.BackendNamespace != "" && !dnsLabel(req.BackendNamespace, 63) {
			return errors.New("enter a valid Kubernetes namespace for the wallet or connector, or leave that field blank")
		}
		req.BackendURL = origin.String()
	default:
		return errors.New("choose how to connect the real adapter")
	}
	return nil
}

func adapterOrigin(raw string, allowClusterHTTP bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "%#\\") ||
		!dnsSubdomain(strings.ToLower(u.Hostname())) || !strings.Contains(u.Hostname(), ".") ||
		net.ParseIP(u.Hostname()) != nil || loopbackHost(u.Host) ||
		strings.HasSuffix(strings.ToLower(u.Hostname()), ".localhost") || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("enter a complete adapter or backend origin without credentials or a path")
	}
	if u.Scheme != "https" && !(allowClusterHTTP && u.Scheme == "http" && strings.HasSuffix(u.Hostname(), ".svc.cluster.local")) {
		return nil, errors.New("use HTTPS or a private Kubernetes service for the deployed adapter's backend")
	}
	u.Path = ""
	return u, nil
}

const realAdapterDNSCheck = `const dns = require('node:dns');
const net = require('node:net');
const blocked = new net.BlockList();
for (const [address, bits] of [['0.0.0.0',8], ['127.0.0.0',8], ['169.254.0.0',16], ['224.0.0.0',4], ['240.0.0.0',4]]) blocked.addSubnet(address,bits);
blocked.addAddress('::', 'ipv6'); blocked.addAddress('::1', 'ipv6');
blocked.addSubnet('fe80::',10,'ipv6'); blocked.addSubnet('ff00::',8,'ipv6');
const lookup = (hostname, options, cb) => dns.lookup(hostname, {all:true}, (error, addresses) => {
  if (error) return cb(error);
  const allowed = addresses.filter(a => !blocked.check(a.address, a.family === 6 ? 'ipv6' : 'ipv4'));
  if (!allowed.length) return cb(new Error('The health address resolves to an unusable destination'));
  return options.all ? cb(null, allowed) : cb(null, allowed[0].address, allowed[0].family);
});`

const realAdapterProbe = realAdapterDNSCheck + `
const fs = require('node:fs');
const {target, tcp} = JSON.parse(fs.readFileSync(0, 'utf8'));
const test = new URL(target);
if (net.isIP(test.hostname)) throw new Error('Use a DNS hostname for the health address');
const fail = error => {console.error(error.code || error.message);process.exitCode=1;};
if (tcp) {
  const socket = net.connect({host:test.hostname, port:Number(test.port), lookup}, () => {
    console.log('connected');
    socket.destroy();
  });
  socket.setTimeout(7000, () => socket.destroy(new Error('adapter port check timed out')));
  socket.on('error', fail);
} else {
  const request = require(test.protocol === 'https:' ? 'node:https' : 'node:http').request;
  const req = request(test, {lookup, signal:AbortSignal.timeout(7000)}, response => {
    response.destroy();
    console.log(response.statusCode);
  });
  req.on('error', fail);
  req.end();
}`

func (c cluster) probeRealAdapter(ctx context.Context, namespace, workload, container, origin, path string) error {
	probe, err := url.JoinPath(origin, path)
	if err != nil {
		return err
	}
	input, _ := json.Marshal(map[string]any{"target": probe, "tcp": path == ""})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := c.kubectl(ctx, input, "-n", namespace, "exec", "-i", "deployment/"+workload,
		"--container", container, "--", "node", "-e", realAdapterProbe)
	if err != nil {
		return fmt.Errorf("health check from %s: %w", workload, err)
	}
	status := strings.TrimSpace(string(out))
	if path == "" {
		if status != "connected" {
			return errors.New("the Hub could not confirm the adapter's callback listener")
		}
		return nil
	}
	if len(status) != 3 || status[0] != '2' {
		return fmt.Errorf("health endpoint returned HTTP %s; expected a successful response", status)
	}
	return nil
}

func (c cluster) applyRealAdapter(ctx context.Context, req realAdapterRequest, progress func(string)) error {
	records, err := c.realDFSPRecords(ctx)
	if err != nil {
		return err
	}
	_, registered := records[req.DFSP]
	if !registered {
		adapters, err := c.adapters(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(adapters, func(adapter dfspAdapter) bool {
			return adapter.DFSP == req.DFSP && adapter.Backend == "real"
		}) {
			return errors.New("onboard the participant as a real DFSP in AMDTK first")
		}
	}
	namespace := "dfsp-real-" + strings.ToLower(req.DFSP)
	base := req.CallbackURL
	if req.Mode == "deploy" {
		base = "http://scheme-adapter." + namespace + ".svc.cluster.local:4000"
	}
	if _, err := c.planCallbackBase(ctx, req.DFSP, base); err != nil {
		return err
	}
	if req.Mode == "deploy" {
		if err := c.deployRealAdapter(ctx, req, namespace, progress); err != nil {
			return err
		}
		progress("Checking that the Hub can reach the new adapter")
	} else {
		progress("Checking the HTTPS health endpoint from the Hub")
	}
	healthPath := req.HealthPath
	if req.Mode == "deploy" {
		// The SDK's inbound listener only accepts FSPIOP routes. Deployment
		// readiness already checked the SDK's separate outbound health API.
		healthPath = ""
	}
	if err := c.probeRealAdapter(ctx, c.namespace, c.switchRelease+"-centralledger-service",
		"centralledger-service", base, healthPath); err != nil {
		return err
	}
	progress("Registering the Hub callbacks without replacing existing endpoints")
	if err := c.connectCallbackBase(ctx, req.DFSP, base); err != nil {
		return err
	}
	if !registered {
		if err := c.recordRealDFSP(ctx, req.DFSP); err != nil {
			return err
		}
	}
	if _, err := c.kubectl(ctx, nil, "-n", c.namespace, "annotate", "configmap", realDFSPRecordName(req.DFSP),
		realAdapterConnection+"="+req.Mode, "--overwrite"); err != nil {
		return fmt.Errorf("callbacks were registered but AMDTK could not save the adapter connection: %w", err)
	}
	progress("Hub callbacks registered for " + req.DFSP)
	return nil
}
