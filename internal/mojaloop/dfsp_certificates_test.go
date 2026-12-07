package mojaloop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDFSPCertificateValidatesCSRAndClientUsage(t *testing.T) {
	const hostname = "dfsp-sim-mtn-scheme-adapter.dfsp-mtn.svc.cluster.local"
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := x509.Certificate{
		Subject: pkix.Name{CommonName: dfspSandboxCAName}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	root, err := x509.CreateCertificate(rand.Reader, &ca, &ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	csrPEM := func(key *ecdsa.PrivateKey) string {
		t.Helper()
		csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}))
	}
	certificatePEM := func(usage x509.ExtKeyUsage) string {
		t.Helper()
		leaf := &x509.Certificate{
			Subject: pkix.Name{CommonName: hostname}, DNSNames: []string{hostname},
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		}
		certificate, err := x509.CreateCertificate(rand.Reader, leaf, &ca, &leafKey.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}))
	}
	trust := mcmCA{Root: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root}))}
	current := csrPEM(leafKey)
	client := certificatePEM(x509.ExtKeyUsageClientAuth)
	if err := validateSandboxLeaf(current, client, trust, hostname); err != nil {
		t.Fatalf("expected the matching simulator certificate to validate: %v", err)
	}
	enrollment := mcmEnrollment{CSR: current, Certificate: client, State: "CERT_SIGNED", Validation: "VALID"}
	d := &dashboard{}
	if d.sandboxEnrollmentID("MTN", trust, enrollment) != "mtn" || d.sandboxEnrollmentID("Orange", trust, enrollment) != "" {
		t.Fatal("sandbox enrollment did not resolve only the matching lowercase Hub ID")
	}
	if err := validateClientCertificate(csrPEM(caKey), client, trust); err == nil {
		t.Fatal("accepted a certificate for another CSR")
	}
	if err := validateClientCertificate(current, certificatePEM(x509.ExtKeyUsageServerAuth), trust); err == nil {
		t.Fatal("accepted a certificate with server-only usage")
	}
	if err := validateSandboxLeaf(current, client, trust, "unexpected.example.com"); err == nil {
		t.Fatal("accepted the wrong simulator identity")
	}
	target := cluster{vault: defaultVaultSettings(), run: func(_ context.Context, input []byte, _ string, _ ...string) ([]byte, error) {
		var request struct{ CSR, CommonName string }
		if err := json.Unmarshal(input, &request); err != nil {
			t.Fatal(err)
		}
		if request.CSR == "" {
			return json.Marshal(dfspVaultResponse{Root: trust.Root, Chain: trust.Root})
		}
		if request.CSR != current || request.CommonName != hostname {
			t.Fatal("Vault signing request did not use the existing CSR and selected name")
		}
		return json.Marshal(dfspVaultResponse{Certificate: client})
	}}
	vaultCA, signed, err := target.signRealDFSPCertificate(context.Background(), hostname, mcmCA{}, mcmEnrollment{CSR: current}, func(string) {})
	if err != nil || signed != client || !sameDFSPCA(vaultCA, trust) {
		t.Fatalf("unexpected Vault-signed certificate bundle: %v", err)
	}
	if err := validateClientCertificate(current, signed, vaultCA); err != nil {
		t.Fatal(err)
	}
	if _, _, err := target.signRealDFSPCertificate(context.Background(), "", trust, mcmEnrollment{CSR: current}, func(string) {}); err == nil {
		t.Fatal("signed an unnamed CSR without a requested DNS name")
	}
	trust.Chain = "-----BEGIN PRIVATE KEY-----\nYWJj\n-----END PRIVATE KEY-----"
	if err := validateClientCertificate(current, client, trust); err == nil {
		t.Fatal("accepted a private key in the CA chain")
	}
}

func TestDFSPCertificateStatusPreservesMCMIdentifierAndUsesLatestCSR(t *testing.T) {
	target := cluster{run: func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "bearer-token") {
			t.Fatal("MCM token appeared in the command arguments")
		}
		var req struct{ Method, Path, Token string }
		if err := json.Unmarshal(input, &req); err != nil || req.Token != "bearer-token" || req.Method != "GET" {
			t.Fatal("expected a read-only MCM request with the bearer token on stdin")
		}
		var body string
		switch req.Path {
		case "/dfsps/MTN/ca":
			body = `{"rootCertificate":null}`
		case "/dfsps/MTN/enrollments/outbound":
			body = `[{"id":2,"state":"CSR_LOADED","csr":"current"},{"id":1,"state":"CERT_SIGNED","csr":"old"}]`
		default:
			t.Fatalf("unexpected MCM path %q", req.Path)
		}
		return json.Marshal(map[string]any{"status": 200, "body": body})
	}}
	mcm := mcmCertificateClient{cluster: target, token: "bearer-token"}
	ca, enrollment, err := mcm.current(context.Background(), "/dfsps/MTN")
	if err != nil || ca.Root != "" || enrollment.ID != "2" || !strings.EqualFold(enrollment.CSR, "current") {
		t.Fatalf("unexpected enrollment %s state %s, error %v", enrollment.ID, enrollment.State, err)
	}
}
