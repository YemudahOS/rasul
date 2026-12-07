package mojaloop

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const dfspSandboxPKI = "rasul-dfsp-sandbox"
const dfspSandboxCAName = "Rasul DFSP Sandbox CA"

func simulatorHost(id string) string {
	return "dfsp-sim-" + id + "-scheme-adapter.dfsp-" + id + ".svc.cluster.local"
}

func (d *dashboard) sandboxEnrollmentID(mcmID string, ca mcmCA, enrollment mcmEnrollment) string {
	id := strings.ToLower(mcmID)
	if !dfspID.MatchString(id) || !isParticipantID(id) || enrollment.State != "CERT_SIGNED" || enrollment.Validation != "VALID" {
		return ""
	}
	roots, err := certificatePEMs(ca.Root)
	if err != nil || len(roots) != 1 || validateSandboxLeaf(enrollment.CSR, enrollment.Certificate, ca, simulatorHost(id)) != nil {
		return ""
	}
	switch roots[0].Subject.CommonName {
	case dfspSandboxCAName:
		return id
	case rasulSandboxCAName:
		if d.vaultFile != "" {
			local, _, err := readRasulSandboxCA(d.vaultFile + ".simulator-ca.json")
			if err == nil && roots[0].Equal(local) {
				return id
			}
		}
	}
	return ""
}

func simulatorCSR(raw, host string) (*x509.CertificateRequest, error) {
	csr, err := parseDFSPCSR(raw)
	if err != nil {
		return nil, err
	}
	if csr.Subject.CommonName != "" && !strings.EqualFold(csr.Subject.CommonName, host) || len(csr.IPAddresses)+len(csr.EmailAddresses)+len(csr.URIs) != 0 {
		return nil, errors.New("the existing CSR requests an identity outside the selected simulator service")
	}
	for _, name := range csr.DNSNames {
		if !strings.EqualFold(name, host) {
			return nil, errors.New("the existing CSR requests a DNS name outside the selected simulator service")
		}
	}
	return csr, nil
}

func (d *dashboard) signSandboxDFSPCertificate(ctx context.Context, req dfspCertificateRequest, existingCA mcmCA, enrollment mcmEnrollment, progress func(string)) (mcmCA, string, error) {
	id := strings.ToLower(req.DFSP)
	host := simulatorHost(id)
	csr, err := simulatorCSR(enrollment.CSR, host)
	if err != nil {
		return mcmCA{}, "", err
	}
	if req.Issuer == "rasul" {
		return d.signWithRasulSandboxCA(csr, host, existingCA, enrollment, progress)
	}
	admin := vaultMCMAdmin{cluster: d.cluster, token: req.VaultToken}
	progress("Checking the dedicated Vault simulator issuer")
	ca, err := admin.ensureDFSPSandboxCA(ctx)
	if err != nil {
		return mcmCA{}, "", err
	}
	if existingCA.Root != "" && !sameDFSPCA(existingCA, ca) {
		return mcmCA{}, "", errors.New("the DFSP already trusts a different CA chain; use its approved issuer")
	}
	if enrollment.Certificate != "" && validateSandboxLeaf(enrollment.CSR, enrollment.Certificate, ca, host) == nil {
		progress("Reusing the simulator certificate already stored in Connection Manager")
		return ca, enrollment.Certificate, nil
	}
	// Store the public certificate before calling MCM so a retry can reuse it.
	digest := sha256.Sum256(append([]byte(req.DFSP+"\x00"+enrollment.ID.String()+"\x00"), csr.Raw...))
	cache := fmt.Sprintf("%s.dfsp-%x.json", d.vaultFile, digest[:16])
	var cached struct{ Certificate string }
	raw, err := os.ReadFile(cache)
	if err == nil && json.Unmarshal(raw, &cached) == nil && validateSandboxLeaf(enrollment.CSR, cached.Certificate, ca, host) == nil {
		progress("Reusing the certificate already issued for this enrollment")
		return ca, cached.Certificate, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return mcmCA{}, "", fmt.Errorf("read the issued certificate for this enrollment: %w", err)
	}
	role := "sim-" + id
	if err := admin.ensureDFSPSandboxRole(ctx, role, host); err != nil {
		return mcmCA{}, "", err
	}
	progress("Signing the existing CSR for the simulator adapter DNS name")
	out, err := admin.write(ctx, dfspSandboxPKI+"/sign/"+role, map[string]any{
		"csr": enrollment.CSR, "common_name": host, "alt_names": host, "ttl": "168h",
	})
	if err != nil {
		return mcmCA{}, "", err
	}
	var signed struct{ Data struct{ Certificate string } }
	if err := json.Unmarshal(out, &signed); err != nil || signed.Data.Certificate == "" {
		return mcmCA{}, "", errors.New("Vault did not return a signed simulator certificate")
	}
	if err := validateSandboxLeaf(enrollment.CSR, signed.Data.Certificate, ca, host); err != nil {
		return mcmCA{}, "", err
	}
	if err := writeSettings(cache, signed.Data); err != nil {
		return mcmCA{}, "", fmt.Errorf("save the public certificate for this enrollment: %w", err)
	}
	return ca, signed.Data.Certificate, nil
}

func validateSandboxLeaf(csr, certificate string, ca mcmCA, host string) error {
	if err := validateClientCertificate(csr, certificate, ca); err != nil {
		return err
	}
	certs, _ := certificatePEMs(certificate)
	leaf := certs[0]
	if leaf.Subject.CommonName != host || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != host ||
		len(leaf.IPAddresses)+len(leaf.EmailAddresses)+len(leaf.URIs) != 0 {
		return errors.New("the issuer signed a certificate outside the selected simulator DNS identity")
	}
	return nil
}

func (v vaultMCMAdmin) ensureDFSPSandboxCA(ctx context.Context) (mcmCA, error) {
	out, err := v.cli(ctx, nil, "secrets", "list", "-format=json")
	if err != nil {
		return mcmCA{}, vaultAdminError("list", "secrets engines", err)
	}
	var mounts map[string]struct{ Type string }
	if err := json.Unmarshal(out, &mounts); err != nil {
		return mcmCA{}, errors.New("could not read Vault secrets engines")
	}
	if mount, ok := mounts[dfspSandboxPKI+"/"]; ok {
		if mount.Type != "pki" {
			return mcmCA{}, errors.New("the simulator issuer path is already used by another Vault engine")
		}
	} else if _, err := v.write(ctx, "sys/mounts/"+dfspSandboxPKI, map[string]any{
		"type": "pki", "description": "AMDTK DFSP simulator certificates", "config": map[string]string{"max_lease_ttl": "8760h"},
	}); err != nil {
		return mcmCA{}, err
	}
	exists, err := v.hasDefaultIssuer(ctx, dfspSandboxPKI)
	if err != nil {
		return mcmCA{}, err
	}
	if !exists {
		if _, err := v.write(ctx, dfspSandboxPKI+"/root/generate/internal", map[string]any{
			"common_name": dfspSandboxCAName, "issuer_name": dfspSandboxPKI, "ttl": "8760h", "key_type": "rsa", "key_bits": 3072,
		}); err != nil {
			return mcmCA{}, err
		}
	}
	issuer, err := v.read(ctx, dfspSandboxPKI+"/issuer/"+dfspSandboxPKI)
	if err != nil {
		return mcmCA{}, err
	}
	certificate, _ := issuer["certificate"].(string)
	chain, err := certificatePEMs(certificate)
	if err != nil || len(chain) != 1 || chain[0].Subject.CommonName != dfspSandboxCAName || !chain[0].IsCA || chain[0].CheckSignatureFrom(chain[0]) != nil {
		return mcmCA{}, errors.New("the configured simulator issuer is missing its expected root certificate")
	}
	return mcmCA{Root: certificate}, nil
}

func (v vaultMCMAdmin) ensureDFSPSandboxRole(ctx context.Context, role, host string) error {
	path := dfspSandboxPKI + "/roles/" + role
	safetyFlags := []string{"allow_any_name", "allow_subdomains", "allow_glob_domains", "allow_wildcard_certificates", "allow_localhost", "allow_ip_sans", "server_flag", "code_signing_flag", "email_protection_flag", "use_csr_common_name", "use_csr_sans"}
	existing, err := v.read(ctx, path)
	if err != nil {
		return err
	}
	if existing == nil {
		settings := map[string]any{
			"issuer_ref": dfspSandboxPKI, "allowed_domains": []string{host}, "allow_bare_domains": true,
			"client_flag": true, "ttl": "168h", "max_ttl": "168h", "key_type": "any",
		}
		for _, name := range safetyFlags {
			settings[name] = false
		}
		_, err := v.write(ctx, path, settings)
		return err
	}
	domains, _ := existing["allowed_domains"].([]any)
	if len(domains) != 1 || domains[0] != host || existing["issuer_ref"] != dfspSandboxPKI || existing["client_flag"] != true {
		return errors.New("the existing Vault role does not match this simulator identity")
	}
	for _, name := range safetyFlags {
		if existing[name] != false {
			return errors.New("the existing Vault role allows settings outside the simulator certificate profile")
		}
	}
	return nil
}
