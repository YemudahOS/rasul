package mojaloop

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

var mcmDFSPID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

type mcmParticipant struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	MonetaryZoneID string `json:"monetaryZoneId"`
}

type mcmCA struct {
	Root  string `json:"rootCertificate"`
	Chain string `json:"intermediateChain"`
}

type mcmEnrollment struct {
	ID          json.Number `json:"id"`
	CSR         string      `json:"csr"`
	Certificate string      `json:"certificate"`
	State       string      `json:"state"`
	Validation  string      `json:"validationState"`
}

type dfspCertificateRequest struct {
	DFSP            string `json:"dfsp"`
	Action          string `json:"action"`
	MCMToken        string `json:"mcmToken"`
	VaultToken      string `json:"vaultToken"`
	Issuer          string `json:"issuer"`
	Confirmed       bool   `json:"confirmed"`
	Enrollment      string `json:"enrollment"`
	Currency        string `json:"currency"`
	RootCertificate string `json:"rootCertificate"`
	Chain           string `json:"intermediateChain"`
	Certificate     string `json:"certificate"`
	CommonName      string `json:"commonName"`
}

func (d *dashboard) dfspCertificates(w http.ResponseWriter, r *http.Request) {
	var req dfspCertificateRequest
	if !decodeBoundedRequest(w, r, &req, 131072) || !mcmRequestToken(req.MCMToken) || !mcmRequestToken(req.VaultToken) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid certificate request"})
		return
	}
	mcm := mcmCertificateClient{cluster: d.cluster, token: req.MCMToken}
	if req.Action == "list" {
		var participants []mcmParticipant
		if err := mcm.call(r.Context(), "GET", "/dfsps", nil, &participants); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		participants = slices.DeleteFunc(participants, func(dfsp mcmParticipant) bool { return !mcmDFSPID.MatchString(dfsp.ID) })
		if participants == nil {
			participants = []mcmParticipant{}
		}
		writeJSON(w, http.StatusOK, participants)
		return
	}
	if !mcmDFSPID.MatchString(req.DFSP) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select a Connection Manager DFSP"})
		return
	}
	path := "/dfsps/" + req.DFSP
	if req.Action == "vault-ca" {
		ca, err := d.configuredCluster().dfspVaultCA(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ca)
		return
	}
	if req.Action == "status" {
		ca, enrollment, err := mcm.current(r.Context(), path)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		var ledgerStatus string
		sandboxID := d.sandboxEnrollmentID(req.DFSP, ca, enrollment)
		if participants, err := d.cluster.participants(r.Context()); err == nil {
			ledgerStatus = "Participant missing"
			for _, participant := range participants {
				if participant.ID == req.DFSP || participant.ID == sandboxID {
					ledgerStatus = "Participant registered · inactive"
					if participant.Active {
						ledgerStatus = "Participant registered · active"
					}
					break
				}
			}
		}
		commonName := ""
		if csr, err := parseDFSPCSR(enrollment.CSR); err == nil {
			commonName = csr.Subject.CommonName
		}
		ready := ca.Root != "" && validateClientCertificate(enrollment.CSR, enrollment.Certificate, ca) == nil && enrollment.Validation == "VALID"
		result := map[string]any{
			"caRegistered": ca.Root != "", "enrollment": enrollment.ID.String(), "csr": enrollment.CSR,
			"state": enrollment.State, "validation": enrollment.Validation, "ledger": ledgerStatus,
			"sandboxID": sandboxID,
			"ready":     ready, "csrCommonName": commonName, "vaultConfigured": d.configuredCluster().vault.Address != "",
		}
		if ready {
			result["certificate"] = enrollment.Certificate
			result["rootCertificate"] = ca.Root
			result["intermediateChain"] = ca.Chain
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if !slices.Contains([]string{"csr", "sign", "sign-real", "upload", "onboard", "onboard-real", "setup-simulator"}, req.Action) || (req.Action != "csr" && !req.Confirmed) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm the certificate action and provide the required credentials"})
		return
	}
	if req.Action == "sign" {
		id := strings.ToLower(req.DFSP)
		vaultIssuer := (req.Issuer == "" || req.Issuer == "vault") && req.VaultToken != ""
		rasulIssuer := req.Issuer == "rasul" && req.VaultToken == ""
		if d.vaultFile == "" || !dfspID.MatchString(id) || !isParticipantID(id) || (!vaultIssuer && !rasulIssuer) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select a simulator issuer and provide its required credentials"})
			return
		}
	}
	if req.Action == "setup-simulator" {
		id := strings.ToLower(req.DFSP)
		if !dfspID.MatchString(id) || !isParticipantID(id) || !ledgerCurrency.MatchString(req.Currency) ||
			(req.Issuer != "" && req.Issuer != "rasul" && req.Issuer != "vault") ||
			(req.VaultToken != "" && req.Issuer != "vault") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select a sandbox DFSP, its registered currency and a supported issuer"})
			return
		}
	}
	if req.Action == "sign-real" && (req.VaultToken != "" || (req.CommonName != "" && !dnsSubdomain(req.CommonName))) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the configured Vault issuer and enter a valid DNS name for an unnamed CSR"})
		return
	}
	d.startOperation(w, "dfsp-certificate", req.DFSP, "Checking the current Connection Manager enrollment", func(ctx context.Context, progress func(string)) error {
		return d.applyDFSPCertificate(ctx, mcm, path, req, progress)
	})
}

func mcmRequestToken(token string) bool {
	return len(token) <= 8192 && !strings.ContainsAny(token, "\r\n\x00 ")
}

type mcmCertificateClient struct {
	cluster cluster
	token   string
}

func (m mcmCertificateClient) call(ctx context.Context, method, path string, body any, output any) error {
	input, err := json.Marshal(map[string]any{"method": method, "path": path, "token": m.token, "body": body})
	if err != nil {
		return err
	}
	defer clear(input)
	// Keep credentials and certificate data on stdin, outside the exec arguments and operation log.
	const client = `const fs = require('node:fs');
const req = JSON.parse(fs.readFileSync(0, 'utf8'));
const headers = {Accept:'application/json'};
if (req.token) headers.Authorization = 'Bearer ' + req.token;
const options = {method:req.method,headers,redirect:'error',signal:AbortSignal.timeout(6000)};
if (req.body !== null) { headers['Content-Type']='application/json'; options.body=JSON.stringify(req.body); }
fetch('http://127.0.0.1:3001/api' + req.path, options).then(async response => {
  const body = response.ok ? await response.text() : '';
  if (body.length > 1048576) throw new Error();
  process.stdout.write(JSON.stringify({status:response.status,body}));
}).catch(() => {process.exitCode=1});`
	out, err := m.cluster.kubectl(ctx, input, "--namespace", mcmNamespace, "exec", "-i", "deployment/"+mcmFullName+"-api", "--container", "connection-manager-api", "--", "node", "-e", client)
	if err != nil {
		return errors.New("could not reach the Connection Manager API in Kubernetes")
	}
	var result struct {
		Status int
		Body   string
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return errors.New("Connection Manager returned an unreadable response")
	}
	if result.Status == 401 || result.Status == 403 {
		return errors.New("Connection Manager requires a bearer token with permission for this action")
	}
	if result.Status < 200 || result.Status >= 300 {
		return fmt.Errorf("Connection Manager returned HTTP %d for %s %s", result.Status, method, path)
	}
	if output != nil && json.Unmarshal([]byte(result.Body), output) != nil {
		return errors.New("Connection Manager returned an unreadable certificate record")
	}
	return nil
}

func (m mcmCertificateClient) current(ctx context.Context, path string) (mcmCA, mcmEnrollment, error) {
	var ca mcmCA
	var enrollments []mcmEnrollment
	if err := m.call(ctx, "GET", path+"/ca", nil, &ca); err != nil {
		return ca, mcmEnrollment{}, err
	}
	if err := m.call(ctx, "GET", path+"/enrollments/outbound", nil, &enrollments); err != nil {
		return ca, mcmEnrollment{}, err
	}
	var latest mcmEnrollment
	var latestID int64
	for _, enrollment := range enrollments {
		if id, err := enrollment.ID.Int64(); err == nil && id > latestID {
			latest, latestID = enrollment, id
		}
	}
	return ca, latest, nil
}

func (d *dashboard) applyDFSPCertificate(ctx context.Context, mcm mcmCertificateClient, path string, req dfspCertificateRequest, progress func(string)) error {
	ca, enrollment, err := mcm.current(ctx, path)
	if err != nil {
		return err
	}
	if req.Action == "setup-simulator" {
		return d.applySimulatorEnrollment(ctx, mcm, path, req, ca, enrollment, progress)
	}
	if req.Action == "csr" || (req.Action == "sign" && enrollment.CSR == "" && req.Enrollment == "") {
		if enrollment.ID == "" {
			if err := mcm.call(ctx, "POST", path+"/enrollments/outbound/csr", nil, &enrollment); err != nil {
				return err
			}
		} else if req.Action == "csr" {
			return errors.New("this DFSP already has an outbound enrollment; reuse its CSR")
		}
		if req.Action == "csr" {
			progress("CSR generated in Connection Manager")
			return nil
		}
	} else if req.Enrollment == "" || req.Enrollment != enrollment.ID.String() {
		return errors.New("the current enrollment changed; refresh the DFSP certificate status")
	}
	if enrollment.CSR == "" || enrollment.ID == "" {
		return errors.New("generate a CSR before continuing")
	}
	if req.Action == "onboard" || req.Action == "onboard-real" {
		if enrollment.State != "CERT_SIGNED" || enrollment.Validation != "VALID" {
			return errors.New("complete certificate validation before onboarding")
		}
		if err := validateClientCertificate(enrollment.CSR, enrollment.Certificate, ca); err != nil {
			return err
		}
		if req.Action == "onboard-real" {
			return d.onboardRealDFSP(ctx, mcm, path, req, ca, enrollment, progress)
		}
		progress("Publishing the DFSP certificate bundle and IP whitelist through Connection Manager")
		return mcm.call(ctx, "POST", path+"/onboard", nil, nil)
	}
	if enrollment.State == "CERT_SIGNED" && enrollment.Validation == "VALID" && validateClientCertificate(enrollment.CSR, enrollment.Certificate, ca) == nil {
		progress("The existing enrollment already has a valid certificate")
		return nil
	}
	requestedCA := mcmCA{Root: req.RootCertificate, Chain: req.Chain}
	if req.Action == "upload" && requestedCA.Root == "" && requestedCA.Chain == "" {
		requestedCA = ca
	}
	certificate := req.Certificate
	if req.Action == "sign" {
		requestedCA, certificate, err = d.signSandboxDFSPCertificate(ctx, req, ca, enrollment, progress)
		if err != nil {
			return err
		}
	}
	if req.Action == "sign-real" {
		requestedCA, certificate, err = d.configuredCluster().signRealDFSPCertificate(ctx, req.CommonName, ca, enrollment, progress)
		if err != nil {
			return err
		}
	}
	if err := validateClientCertificate(enrollment.CSR, certificate, requestedCA); err != nil {
		return err
	}
	if ca.Root != "" && !sameDFSPCA(ca, requestedCA) {
		return errors.New("this DFSP already trusts a different CA chain; review CA changes in Connection Manager")
	}
	if ca.Root == "" {
		progress("Registering the DFSP CA chain in Connection Manager")
		if err := mcm.call(ctx, "POST", path+"/ca", requestedCA, nil); err != nil {
			return err
		}
	}
	path += "/enrollments/outbound/" + enrollment.ID.String()
	if strings.TrimSpace(enrollment.Certificate) != strings.TrimSpace(certificate) {
		progress("Submitting the signed certificate to the existing enrollment")
		if err := mcm.call(ctx, "POST", path+"/certificate", map[string]string{"certificate": certificate}, nil); err != nil {
			return err
		}
	}
	var verified mcmEnrollment
	if err := mcm.call(ctx, "POST", path+"/validate", nil, &verified); err != nil {
		return err
	}
	if verified.Validation != "VALID" {
		return errors.New("Connection Manager could not validate this enrollment; review its certificate details")
	}
	progress("Certificate validated. The DFSP is ready for certificate onboarding.")
	return nil
}

func (d *dashboard) applySimulatorEnrollment(ctx context.Context, mcm mcmCertificateClient, path string, req dfspCertificateRequest, ca mcmCA, enrollment mcmEnrollment, progress func(string)) error {
	if req.Enrollment != enrollment.ID.String() {
		return errors.New("the current enrollment changed; refresh the DFSP certificate status")
	}
	if err := d.cluster.checkSimulatorParticipant(ctx, strings.ToLower(req.DFSP)); err != nil {
		return err
	}
	var participants []mcmParticipant
	if err := mcm.call(ctx, "GET", "/dfsps", nil, &participants); err != nil {
		return err
	}
	var currency string
	for _, participant := range participants {
		if participant.ID == req.DFSP {
			currency = participant.MonetaryZoneID
		} else if strings.EqualFold(participant.ID, req.DFSP) {
			return errors.New("multiple Connection Manager DFSPs map to this simulator ID")
		}
	}
	if !ledgerCurrency.MatchString(currency) {
		return errors.New("set an ISO currency in this DFSP's Connection Manager monetary zone")
	}
	if currency != req.Currency {
		return errors.New("the DFSP's currency changed; refresh DFSPs before setting up the simulator")
	}
	id := d.sandboxEnrollmentID(req.DFSP, ca, enrollment)
	if id == "" {
		if d.vaultFile == "" {
			return errors.New("the sandbox issuer is unavailable")
		}
		sign := req
		sign.Action = "sign"
		if sign.Issuer == "" {
			sign.Issuer = "rasul"
		}
		if sign.Issuer == "vault" && sign.VaultToken == "" {
			return setupInputNeeded("Enter the Vault administrator token to sign the simulator certificate.")
		}
		progress("Generating or reusing the simulator CSR and validating its certificate")
		if err := d.applyDFSPCertificate(ctx, mcm, path, sign, progress); err != nil {
			return err
		}
		ca, enrollment, err := mcm.current(ctx, path)
		if err != nil {
			return err
		}
		id = d.sandboxEnrollmentID(req.DFSP, ca, enrollment)
		if id == "" {
			return errors.New("this DFSP needs a validated certificate from its approved sandbox issuer")
		}
	}
	progress("Publishing the simulator certificate bundle and IP whitelist through Connection Manager")
	if err := mcm.call(ctx, "POST", path+"/onboard", nil, nil); err != nil {
		return err
	}
	return d.configuredCluster().setupSimulator(ctx, deploymentRequest{
		Component: "simulator", DFSP: id, Callbacks: true, sandboxCurrency: currency,
	}, progress)
}

func parseDFSPCSR(raw string) (*x509.CertificateRequest, error) {
	block, rest := pem.Decode([]byte(strings.TrimSpace(raw)))
	if block == nil || block.Type != "CERTIFICATE REQUEST" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("Connection Manager must provide a PEM certificate signing request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, errors.New("the certificate signing request has an invalid signature")
	}
	return csr, nil
}

func certificatePEMs(raw string) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	remaining := []byte(strings.TrimSpace(raw))
	for len(remaining) > 0 {
		if !bytes.HasPrefix(remaining, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, errors.New("upload PEM certificate blocks only")
		}
		block, rest := pem.Decode(remaining)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("upload PEM certificate blocks only")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("could not parse a PEM certificate")
		}
		certs = append(certs, cert)
		remaining = bytes.TrimSpace(rest)
	}
	return certs, nil
}

func sameDFSPCA(a, b mcmCA) bool {
	for _, pair := range [][2]string{{a.Root, b.Root}, {a.Chain, b.Chain}} {
		first, firstErr := certificatePEMs(pair[0])
		second, secondErr := certificatePEMs(pair[1])
		if firstErr != nil || secondErr != nil || !slices.EqualFunc(first, second, func(x, y *x509.Certificate) bool { return x.Equal(y) }) {
			return false
		}
	}
	return true
}

func validateClientCertificate(csrPEM, certificate string, ca mcmCA) error {
	csr, err := parseDFSPCSR(csrPEM)
	if err != nil {
		return err
	}
	leaf, err := certificatePEMs(certificate)
	if err != nil || len(leaf) != 1 || leaf[0].IsCA || !slices.Contains(leaf[0].ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
		return errors.New("provide one leaf certificate with TLS client authentication usage")
	}
	if !bytes.Equal(leaf[0].RawSubjectPublicKeyInfo, csr.RawSubjectPublicKeyInfo) {
		return errors.New("the signed certificate does not match the selected CSR")
	}
	if csr.Subject.CommonName != "" && !strings.EqualFold(leaf[0].Subject.CommonName, csr.Subject.CommonName) {
		return errors.New("the certificate common name does not match the selected CSR")
	}
	for _, name := range csr.DNSNames {
		if !slices.ContainsFunc(leaf[0].DNSNames, func(candidate string) bool { return strings.EqualFold(candidate, name) }) {
			return errors.New("the certificate is missing a DNS name from the selected CSR")
		}
	}
	roots, err := certificatePEMs(ca.Root)
	if err != nil || len(roots) != 1 || !roots[0].IsCA || roots[0].CheckSignatureFrom(roots[0]) != nil {
		return errors.New("provide one self-signed root CA certificate")
	}
	chain, err := certificatePEMs(ca.Chain)
	if err != nil {
		return err
	}
	rootPool, chainPool := x509.NewCertPool(), x509.NewCertPool()
	rootPool.AddCert(roots[0])
	for _, cert := range chain {
		if !cert.IsCA {
			return errors.New("the intermediate chain must contain only CA certificates")
		}
		chainPool.AddCert(cert)
	}
	if _, err := leaf[0].Verify(x509.VerifyOptions{Roots: rootPool, Intermediates: chainPool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return errors.New("the certificate is expired, not yet valid, or not signed by the supplied CA chain")
	}
	return nil
}
