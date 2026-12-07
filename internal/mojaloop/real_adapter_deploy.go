package mojaloop

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"text/template"
)

const realAdapterSDK = "mojaloop/sdk-scheme-adapter:v23.4.0"

//go:embed real_adapter_manifest.yaml
var realAdapterManifest string

var realAdapterTemplate = template.Must(template.New("real adapter").Parse(realAdapterManifest))

// The pinned SDK uses HTTP for its backend and for Hub traffic without mTLS.
// Keep those SDK-facing listeners on loopback and verify upstream HTTPS.
const backendHTTPSBridge = realAdapterDNSCheck + `
const http = require('node:http');
const https = require('node:https');
for (const [port, target] of Object.entries(JSON.parse(process.env.HTTPS_UPSTREAMS))) {
  const origin = new URL(target);
  if (net.isIP(origin.hostname)) throw new Error('Use a DNS hostname for HTTPS upstreams');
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
  }).listen(Number(port), '127.0.0.1');
}`

func (c cluster) realAdapterResources(req realAdapterRequest, namespace string) ([]byte, error) {
	return renderRealAdapter(req, namespace, c.namespace, c.switchService("account-lookup-service"),
		c.switchService("quoting-service"), c.switchService("ml-api-adapter-service"), c.switchService("transaction-requests-service"), nil)
}

func renderRealAdapter(req realAdapterRequest, namespace, hubNamespace, als, quotes, transfers, transactions string, standalone *dfspAdapterSettings) ([]byte, error) {
	backend, err := url.Parse(req.BackendURL)
	if err != nil {
		return nil, err
	}
	backendEndpoint := backend.Host
	upstreams := map[string]string{}
	if backend.Scheme == "https" {
		backendEndpoint = "127.0.0.1:4080"
		upstreams["4080"] = req.BackendURL
	}
	if standalone != nil {
		for i, endpoint := range []*string{&als, &quotes, &transfers, &transactions} {
			if standalone.MutualTLS {
				*endpoint = strings.TrimPrefix(*endpoint, "https://")
			} else {
				port := fmt.Sprint(4090 + i)
				upstreams[port] = *endpoint
				*endpoint = "127.0.0.1:" + port
			}
		}
	}
	bridgeArgs, err := json.Marshal([]string{"node", "-e", backendHTTPSBridge})
	if err != nil {
		return nil, err
	}
	upstreamJSON, err := json.Marshal(upstreams)
	if err != nil {
		return nil, err
	}
	var manifest bytes.Buffer
	err = realAdapterTemplate.Execute(&manifest, map[string]any{
		"DFSP": req.DFSP, "Namespace": namespace, "HubNamespace": hubNamespace,
		"BackendNamespace": req.BackendNamespace, "BackendOrigin": req.BackendURL,
		"BackendEndpoint": backendEndpoint, "UseBridge": len(upstreams) > 0,
		"BridgeArgs": string(bridgeArgs), "HTTPSUpstreams": string(upstreamJSON), "SDK": realAdapterSDK,
		"ALS": als, "Quotes": quotes, "Transfers": transfers, "TransactionRequests": transactions,
		"Standalone": standalone, "CallbackProxy": dfspCallbackProxy,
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
