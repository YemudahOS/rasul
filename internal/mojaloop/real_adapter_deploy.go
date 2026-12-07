package mojaloop

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"text/template"
)

const realAdapterSDK = "mojaloop/sdk-scheme-adapter:v23.4.0"

//go:embed real_adapter_manifest.yaml
var realAdapterManifest string

var realAdapterTemplate = template.Must(template.New("real adapter").Parse(realAdapterManifest))

// The pinned SDK uses HTTP for its DFSP backend. This local bridge uses the
// backend's HTTPS origin and verifies its certificate with the normal trust store.
const backendHTTPSBridge = realAdapterDNSCheck + `
const http = require('node:http');
const https = require('node:https');
const origin = new URL(process.env.BACKEND_ORIGIN);
if (net.isIP(origin.hostname)) throw new Error('Use a DNS hostname for the backend address');
http.createServer((incoming, outgoing) => {
  if (!incoming.url.startsWith('/') || incoming.url.startsWith('//')) {outgoing.writeHead(400).end();return;}
  const headers = {...incoming.headers, host:origin.host};
  delete headers.connection;
  delete headers['proxy-authorization'];
  const upstream = https.request(origin, {method:incoming.method, path:incoming.url, headers, lookup,
    signal:AbortSignal.timeout(30000)}, response => {
    outgoing.writeHead(response.statusCode, response.headers);
    response.pipe(outgoing);
  });
  upstream.on('error', () => {
    if (!outgoing.headersSent) outgoing.writeHead(502);
    outgoing.end();
  });
  outgoing.on('close', () => upstream.destroy());
  incoming.pipe(upstream);
}).listen(4080, '127.0.0.1');`

func (c cluster) realAdapterResources(req realAdapterRequest, namespace string) ([]byte, error) {
	backend, err := url.Parse(req.BackendURL)
	if err != nil {
		return nil, err
	}
	backendEndpoint := backend.Host
	if backend.Scheme == "https" {
		backendEndpoint = "127.0.0.1:4080"
	}
	bridgeArgs, err := json.Marshal([]string{"node", "-e", backendHTTPSBridge})
	if err != nil {
		return nil, err
	}
	var manifest bytes.Buffer
	err = realAdapterTemplate.Execute(&manifest, map[string]any{
		"DFSP": req.DFSP, "Namespace": namespace, "HubNamespace": c.namespace,
		"BackendNamespace": req.BackendNamespace, "BackendOrigin": req.BackendURL,
		"BackendEndpoint": backendEndpoint, "UseBridge": backend.Scheme == "https",
		"BridgeArgs": string(bridgeArgs), "SDK": realAdapterSDK,
		"ALS": c.switchService("account-lookup-service"), "Quotes": c.switchService("quoting-service"),
		"Transfers": c.switchService("ml-api-adapter-service"), "TransactionRequests": c.switchService("transaction-requests-service"),
	})
	return manifest.Bytes(), err
}

func (c cluster) deployRealAdapter(ctx context.Context, req realAdapterRequest, namespace string, progress func(string)) error {
	if namespace == c.namespace || namespace == req.BackendNamespace {
		return errors.New("choose a backend namespace distinct from the adapter namespace")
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
	progress("Checking the staging backend from the cluster")
	if err := c.probeRealAdapter(ctx, c.namespace, c.switchRelease+"-centralledger-service",
		"centralledger-service", req.BackendURL, req.HealthPath); err != nil {
		return err
	}
	exists, err := c.managedNamespace(ctx, req.DFSP, namespace)
	if err != nil {
		return err
	}
	if !exists {
		if err := c.ensureNamespace(ctx, req.DFSP, namespace); err != nil {
			return err
		}
	}
	current, err := c.kubectl(ctx, nil, "-n", namespace, "get", "deployment", "scheme-adapter", "--ignore-not-found", "-o", "json")
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(current)) != 0 {
		var work struct {
			Metadata struct{ Labels, Annotations map[string]string }
		}
		if json.Unmarshal(current, &work) != nil || work.Metadata.Labels[managedLabel] != req.DFSP ||
			work.Metadata.Labels[adapterBackendLabel] != "real" {
			return errors.New("the adapter name is already used by a different deployment")
		}
		if work.Metadata.Annotations["rasul.mojaloop.io/backend-origin"] != req.BackendURL ||
			work.Metadata.Annotations["rasul.mojaloop.io/backend-namespace"] != req.BackendNamespace {
			return errors.New("this deployed adapter already points to a different backend configuration")
		}
	}
	if err := c.ensureDFSPSigningKey(ctx, namespace); err != nil {
		return err
	}
	manifest, err := c.realAdapterResources(req, namespace)
	if err != nil {
		return err
	}
	progress("Deploying the private SDK Scheme Adapter and persistent Redis cache")
	if _, err := c.kubectl(ctx, manifest, "-n", namespace, "apply", "--server-side", "--field-manager=rasul-real-adapter", "-f", "-", "-o", "name"); err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, nil, "-n", namespace, "rollout", "status", "deployment/scheme-adapter",
		"--timeout=4m", "--request-timeout=250s"); err != nil {
		return fmt.Errorf("wait for the real adapter deployment: %w", err)
	}
	progress("Checking backend connectivity from the ready adapter")
	if err := c.probeRealAdapter(ctx, namespace, "scheme-adapter", "scheme-adapter", req.BackendURL, req.HealthPath); err != nil {
		return err
	}
	return nil
}
