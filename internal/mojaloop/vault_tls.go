package mojaloop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const vaultK3sDNS = "vault.vault.svc.cluster.local"
const vaultTLSSecret = "vault-tls"
const mcmVaultTrustSecret = "mcm-vault-ca"

func (d *dashboard) prepareVaultK3sTLS(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request to prepare Vault TLS"})
		return
	}
	d.startOperation(w, "vault-tls", "", "Preparing the K3s Vault listener certificate", d.cluster.ensureVaultK3sTLS)
}

func (c cluster) ensureVaultK3sTLS(ctx context.Context, progress func(string)) error {
	if err := c.ensureServiceNamespace(ctx, vaultNamespace); err != nil {
		return err
	}
	if err := c.ensureServiceNamespace(ctx, mcmNamespace); err != nil {
		return err
	}
	listener, err := c.readVaultSecret(ctx, vaultNamespace, vaultTLSSecret)
	if err != nil {
		return err
	}
	trust, err := c.readVaultSecret(ctx, mcmNamespace, mcmVaultTrustSecret)
	if err != nil {
		return err
	}
	now := time.Now()
	if listener == nil {
		if trust != nil {
			return errors.New("the MCM trust Secret exists but the Vault listener Secret is missing; restore vault/vault-tls before proceeding")
		}
		listener, err = generateVaultListenerCertificate(now)
		if err != nil {
			return err
		}
		if err := c.createVaultSecret(ctx, vaultNamespace, vaultTLSSecret, "kubernetes.io/tls", listener); err != nil {
			return err
		}
		progress("Created the internal Vault listener certificate in vault/vault-tls")
	}
	pair, err := tls.X509KeyPair(listener["tls.crt"], listener["tls.key"])
	if err != nil || !vaultCertificateTrusted(pair, listener["ca.crt"], now) {
		return errors.New("vault/vault-tls must contain a valid tls.crt, matching tls.key, and ca.crt for " + vaultK3sDNS)
	}
	if trust != nil {
		if !vaultCertificateTrusted(pair, trust["ca.crt"], now) {
			return errors.New("mcm-test/mcm-vault-ca does not trust the Vault listener certificate; use the CA Secret that matches your Vault listener")
		}
	} else if err := c.createVaultSecret(ctx, mcmNamespace, mcmVaultTrustSecret, "Opaque", map[string][]byte{"ca.crt": vaultPublicTrustBundle(listener["ca.crt"])}); err != nil {
		return err
	}
	progress("Vault TLS is ready. Use mcm-vault-ca in Configure MCM Vault.")
	return nil
}

func vaultPublicTrustBundle(bundle []byte) []byte {
	var certificates []byte
	for {
		block, rest := pem.Decode(bundle)
		if block == nil {
			return certificates
		}
		bundle = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err == nil {
			certificates = append(certificates, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})...)
		}
	}
}

func generateVaultListenerCertificate(now time.Time) (map[string][]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate the Vault listener key: %w", err)
	}
	certificate := x509.Certificate{
		Subject:               pkix.Name{CommonName: vaultK3sDNS},
		DNSNames:              []string{vaultK3sDNS},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &certificate, &certificate, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create the Vault listener certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode the Vault listener key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return map[string][]byte{
		"tls.crt": certPEM,
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		"ca.crt":  certPEM,
	}, nil
}

func vaultCertificateTrusted(pair tls.Certificate, bundle []byte, now time.Time) bool {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) || len(pair.Certificate) == 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return false
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return false
		}
		intermediates.AddCert(cert)
	}
	_, err = leaf.Verify(x509.VerifyOptions{
		DNSName: vaultK3sDNS, Roots: roots, Intermediates: intermediates, CurrentTime: now,
	})
	return err == nil
}

func (c cluster) readVaultSecret(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	out, err := c.kubectl(ctx, nil, "--namespace", namespace, "get", "secret", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("could not read Secret %s/%s", namespace, name)
	}
	if len(out) == 0 {
		return nil, nil
	}
	var secret struct{ Data map[string][]byte }
	if err := json.Unmarshal(out, &secret); err != nil || secret.Data == nil {
		return nil, fmt.Errorf("Secret %s/%s does not contain certificate data", namespace, name)
	}
	return secret.Data, nil
}

func (c cluster) createVaultSecret(ctx context.Context, namespace, name, kind string, data map[string][]byte) error {
	manifest := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": kind,
		"metadata": map[string]string{"name": name, "namespace": namespace}, "data": data,
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, body, "--namespace", namespace, "create", "-f", "-", "-o", "name"); err != nil {
		return fmt.Errorf("could not create Secret %s/%s; check Kubernetes permissions and retry", namespace, name)
	}
	return nil
}
