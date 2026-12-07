package mojaloop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSimulatorSetupSignsValidatesAndReusesCertificate(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: raw}))
	var enrollment mcmEnrollment
	var ca mcmCA
	var csrf, uploads, publications int
	var real bool
	blockedDeployment := errors.New("the Hub inventory is temporarily unavailable")
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, input []byte, tool string, args ...string) ([]byte, error) {
		if tool == "helm" {
			return nil, blockedDeployment
		}
		if strings.Contains(strings.Join(args, " "), "get configmap") {
			if real {
				return []byte("configmap/real-dfsp-orange"), nil
			}
			return nil, nil
		}
		var request struct {
			Method, Path string
			Body         json.RawMessage
		}
		if err := json.Unmarshal(input, &request); err != nil {
			t.Fatal(err)
		}
		var result any
		switch request.Method + " " + request.Path {
		case "GET /dfsps/Orange/ca":
			result = ca
		case "GET /dfsps/Orange/enrollments/outbound":
			result = []mcmEnrollment{enrollment}
		case "GET /dfsps":
			result = []mcmParticipant{{ID: "Orange", MonetaryZoneID: "LRD"}}
		case "POST /dfsps/Orange/enrollments/outbound/csr":
			csrf++
			enrollment.ID, enrollment.CSR = "7", csr
			result = enrollment
		case "POST /dfsps/Orange/ca":
			if err := json.Unmarshal(request.Body, &ca); err != nil {
				t.Fatal(err)
			}
		case "POST /dfsps/Orange/enrollments/outbound/7/certificate":
			uploads++
			var leaf struct{ Certificate string }
			if err := json.Unmarshal(request.Body, &leaf); err != nil {
				t.Fatal(err)
			}
			if err := validateSandboxLeaf(csr, leaf.Certificate, ca, simulatorHost("orange")); err != nil {
				t.Fatal(err)
			}
			enrollment.Certificate = leaf.Certificate
		case "POST /dfsps/Orange/enrollments/outbound/7/validate":
			enrollment.State, enrollment.Validation = "CERT_SIGNED", "VALID"
			result = enrollment
		case "POST /dfsps/Orange/onboard":
			publications++
			if enrollment.Validation != "VALID" {
				t.Fatal("published an unvalidated certificate")
			}
		default:
			t.Fatalf("unexpected request: %s %s", request.Method, request.Path)
		}
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": 200, "body": string(body)})
	}
	d := &dashboard{cluster: target, vaultFile: filepath.Join(t.TempDir(), "vault.json")}
	mcm := mcmCertificateClient{cluster: target}
	req := dfspCertificateRequest{Action: "setup-simulator", DFSP: "Orange", Currency: "LRD", Issuer: "rasul", Confirmed: true}
	run := func() error {
		return d.applyDFSPCertificate(context.Background(), mcm, "/dfsps/Orange", req, func(string) {})
	}
	real = true
	if err := run(); err == nil || csrf != 0 || uploads != 0 || publications != 0 {
		t.Fatalf("the simulator path modified a real participant: %v", err)
	}
	real = false
	if err := run(); !errors.Is(err, blockedDeployment) || csrf != 1 || uploads != 1 || publications != 1 {
		t.Fatalf("unexpected initial enrollment results: %v", err)
	}
	req.Enrollment = enrollment.ID.String()
	if err := run(); !errors.Is(err, blockedDeployment) || csrf != 1 || uploads != 1 || publications != 2 {
		t.Fatalf("retry failed to reuse the validated certificate: %v", err)
	}
}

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
