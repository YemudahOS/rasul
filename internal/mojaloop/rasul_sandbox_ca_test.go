package mojaloop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestRasulSandboxCASignsAndReusesSimulatorEnrollment(t *testing.T) {
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr := func(names ...string) string {
		t.Helper()
		raw, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, leafKey)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: raw}))
	}
	d := &dashboard{vaultFile: filepath.Join(t.TempDir(), "vault.json")}
	req := dfspCertificateRequest{DFSP: "Orange", Issuer: "rasul"}
	progress := func(string) {}
	enrollment := mcmEnrollment{CSR: csr("external.example.com")}
	if _, _, err := d.signSandboxDFSPCertificate(context.Background(), req, mcmCA{}, enrollment, progress); err == nil {
		t.Fatal("an external identity was signed")
	}
	path := d.vaultFile + ".simulator-ca.json"
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid CSR changed issuer state: %v", err)
	}
	enrollment.CSR = csr()
	ca, certificate, err := d.signSandboxDFSPCertificate(context.Background(), req, mcmCA{}, enrollment, progress)
	if err != nil {
		t.Fatal(err)
	}
	enrollment.Certificate, enrollment.State, enrollment.Validation = certificate, "CERT_SIGNED", "VALID"
	if d.sandboxEnrollmentID("Orange", ca, enrollment) != "orange" || d.sandboxEnrollmentID("MTN", ca, enrollment) != "" ||
		(&dashboard{}).sandboxEnrollmentID("Orange", ca, enrollment) != "" {
		t.Fatal("the simulator certificate was not tied to this issuer and simulator")
	}
	gotCA, gotCertificate, err := d.signSandboxDFSPCertificate(context.Background(), req, ca, enrollment, progress)
	if err != nil || !sameDFSPCA(gotCA, ca) || gotCertificate != certificate {
		t.Fatalf("retry did not reuse the issuer and certificate: %v", err)
	}
	if _, _, err := d.signSandboxDFSPCertificate(context.Background(), req, mcmCA{Root: "another issuer"}, enrollment, progress); err == nil {
		t.Fatal("existing trust chain was accepted for replacement")
	}
}
