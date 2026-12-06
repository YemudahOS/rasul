package mojaloop

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const rasulSandboxCAName = "Rasul Local Sandbox CA"
const simulatorCertLifetime = 7 * 24 * time.Hour

type rasulSandboxCA struct {
	Certificate []byte `json:"certificate"`
	PrivateKey  []byte `json:"privateKey"`
}

func readRasulSandboxCA(path string) (*x509.Certificate, *rsa.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, nil, errors.New("the Rasul simulator CA file must be private and regular")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	defer clear(raw)
	var record rasulSandboxCA
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, nil, errors.New("the Rasul simulator CA file is invalid")
	}
	defer clear(record.PrivateKey)
	cert, certErr := x509.ParseCertificate(record.Certificate)
	key, keyErr := x509.ParsePKCS1PrivateKey(record.PrivateKey)
	if certErr != nil || keyErr != nil || !cert.IsCA || cert.Subject.CommonName != rasulSandboxCAName ||
		!key.PublicKey.Equal(cert.PublicKey) || cert.CheckSignatureFrom(cert) != nil {
		return nil, nil, errors.New("the Rasul simulator CA certificate and key could not be verified")
	}
	return cert, key, nil
}

func createRasulSandboxCA(path string) error {
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return err
	}
	now := time.Now()
	root := &x509.Certificate{
		Subject: pkix.Name{CommonName: rasulSandboxCAName}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{"svc.cluster.local"},
	}
	cert, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".sandbox-ca-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	keyDER := x509.MarshalPKCS1PrivateKey(key)
	defer clear(keyDER)
	writeErr := json.NewEncoder(file).Encode(rasulSandboxCA{Certificate: cert, PrivateKey: keyDER})
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	// Publish the complete file without replacing the issuer if another process created it.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func (d *dashboard) signWithRasulSandboxCA(csr *x509.CertificateRequest, host string, existingCA mcmCA, enrollment mcmEnrollment, progress func(string)) (mcmCA, string, error) {
	path := d.vaultFile + ".simulator-ca.json"
	progress("Checking the Rasul sandbox issuer")
	root, key, err := readRasulSandboxCA(path)
	if errors.Is(err, os.ErrNotExist) && existingCA.Root == "" && existingCA.Chain == "" {
		progress("Creating the dedicated Rasul sandbox CA")
		if err := createRasulSandboxCA(path); err != nil {
			return mcmCA{}, "", fmt.Errorf("create the Rasul sandbox CA: %w", err)
		}
		root, key, err = readRasulSandboxCA(path)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return mcmCA{}, "", errors.New("this DFSP already trusts a CA chain; select its existing issuer or restore the Rasul sandbox CA")
		}
		return mcmCA{}, "", fmt.Errorf("read the Rasul sandbox CA: %w", err)
	}
	ca := mcmCA{Root: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw}))}
	if (existingCA.Root != "" || existingCA.Chain != "") && !sameDFSPCA(existingCA, ca) {
		return mcmCA{}, "", errors.New("this DFSP already trusts a different CA chain; select its existing issuer")
	}
	if enrollment.Certificate != "" && validateSandboxLeaf(enrollment.CSR, enrollment.Certificate, ca, host) == nil {
		return ca, enrollment.Certificate, nil
	}
	now := time.Now()
	expires := now.Add(simulatorCertLifetime)
	if now.Before(root.NotBefore) || expires.After(root.NotAfter) {
		return mcmCA{}, "", errors.New("the Rasul sandbox CA lacks enough remaining validity to sign a simulator certificate")
	}
	progress("Signing the existing CSR for " + host)
	leaf := &x509.Certificate{
		Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: now.Add(-time.Minute), NotAfter: expires, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, root, csr.PublicKey, key)
	if err != nil {
		return mcmCA{}, "", err
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if err := validateSandboxLeaf(enrollment.CSR, cert, ca, host); err != nil {
		return mcmCA{}, "", err
	}
	return ca, cert, nil
}
