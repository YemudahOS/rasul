package mojaloop

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDFSPAdapterResources(t *testing.T) {
	for _, mutualTLS := range []bool{false, true} {
		request := dfspDeployRequest{dfspAdapterSettings: dfspAdapterSettings{
			DFSP: "Winaggregator", BackendURL: "https://wallet.staging.test", HealthPath: "/health",
			ALS: "https://als.staging.test", Quotes: "https://quotes.staging.test",
			Transfers: "https://payments.staging.test", Transactions: "https://transactions.staging.test",
			CallbackHost: "winaggregator.staging.test", CallbackSources: []string{"192.0.2.15"}, MutualTLS: mutualTLS,
		}}
		if err := request.validate(); err != nil {
			t.Fatal(err)
		}
		settings := request.dfspAdapterSettings
		req := realAdapterRequest{DFSP: settings.DFSP, BackendURL: settings.BackendURL}
		raw, err := renderRealAdapter(req, dfspOperatorNamespace, "kube-system", settings.ALS, settings.Quotes, settings.Transfers, settings.Transactions, &settings)
		if err != nil {
			t.Fatal(err)
		}
		manifest := string(raw)
		for _, want := range []string{`value: "Winaggregator"`, "redis:7.4.7-alpine", "winaggregator.staging.test", "192.0.2.15/32", "port: 4081", "rasul-dfsp-callback-tls"} {
			if !strings.Contains(manifest, want) {
				t.Errorf("the standalone manifest is missing %q", want)
			}
		}
		if strings.Contains(manifest, "{name: outbound, port: 4001") {
			t.Error("the private wallet-facing API is published without a wallet namespace")
		}
		if mutualTLS {
			if !strings.Contains(manifest, `name: PEER_ENDPOINT, value: "payments.staging.test"`) ||
				!strings.Contains(manifest, "rasul-hub-client-tls") {
				t.Error("mutual TLS should use the Hub host and mount the client certificate")
			}
		} else if !strings.Contains(manifest, `name: PEER_ENDPOINT, value: "127.0.0.1:4092"`) ||
			!strings.Contains(manifest, "https://payments.staging.test") {
			t.Error("standard TLS should use an HTTPS bridge")
		}
		request.CallbackSources = []string{"0.0.0.0/0"}
		if err := request.validate(); err == nil {
			t.Error("accepted a callback allowlist open to the public")
		}
	}
}

func TestDFSPDeploymentPreparesOnlyLocalKubernetes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k3s.yaml")
	target := cluster{kubeconfig: path, context: "default", timeout: time.Second}
	var applied, healthChecked, hubChecked bool
	target.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		if program == "systemctl" && command == "is-active --quiet k3s" {
			return nil, nil
		}
		if program != "kubectl" || !strings.HasPrefix(command, "--kubeconfig "+path+" --context default ") {
			t.Fatalf("unexpected command %s %s", program, command)
		}
		switch {
		case strings.Contains(command, "get deployment/traefik"):
			return []byte("deployment.apps/traefik"), nil
		case strings.Contains(command, "wait --for=condition=Ready nodes"), strings.Contains(command, "rollout status"), strings.Contains(command, "scale deployment/scheme-adapter"):
		case strings.Contains(command, "get namespace rasul-dfsp-adapter"):
			return []byte(`{"metadata":{"labels":{"rasul.mojaloop.io/dfsp":"Winaggregator"}},"status":{"phase":"Active"}}`), nil
		case strings.Contains(command, "get deployment scheme-adapter"):
		case strings.Contains(command, "get secret dfsp-jws"):
			return []byte("secret/dfsp-jws"), nil
		case strings.Contains(command, "apply --server-side"):
			if strings.Contains(string(input), "kind: Ingress") && !strings.Contains(command, "--dry-run=server") {
				applied = true
			}
		case strings.Contains(command, "exec -i deployment/scheme-adapter"):
			if strings.Contains(string(input), `"origins"`) {
				hubChecked = true
				return nil, nil
			}
			healthChecked = true
			return []byte("200"), nil
		default:
			t.Fatalf("unexpected cluster command %s", command)
		}
		return nil, nil
	}
	d := newDashboard(context.Background(), target, "test-dashboard-password")
	d.roleFile = filepath.Join(t.TempDir(), "role.json")
	d.dfsp = target
	d.dfspBootstrap = &ubuntuSetup{
		cluster: target, adminConfig: path,
		find: func(name string) (string, error) {
			if name != "k3s" {
				t.Fatalf("searched for an unexpected tool %s", name)
			}
			return name, nil
		},
	}
	if err := writeSettings(path, "k3s config"); err != nil {
		t.Fatal(err)
	}
	req := dfspDeployRequest{dfspAdapterSettings: dfspAdapterSettings{
		DFSP: "Winaggregator", BackendURL: "https://wallet.staging.test", HealthPath: "/health",
		ALS: "https://hub.staging.test", Quotes: "https://hub.staging.test",
		Transfers: "https://hub.staging.test", Transactions: "https://hub.staging.test",
		CallbackHost: "winaggregator.staging.test", CallbackSources: []string{"192.0.2.15"},
	}}
	req.CallbackCert, req.CallbackKey = testDFSPCertificate(t, req.CallbackHost)
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	if err := d.applyDFSP(context.Background(), req, func(string) {}); err != nil {
		t.Fatal(err)
	}
	settings, err := d.dfspSettings()
	if err != nil || settings.CallbackHost != req.CallbackHost || !applied || !healthChecked || !hubChecked {
		t.Fatalf("settings or deployment state is incomplete: %v, apply=%t, wallet=%t, hub=%t", err, applied, healthChecked, hubChecked)
	}
}

func testDFSPCertificate(t *testing.T, host string) (string, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, &cert, &cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey}))
}
