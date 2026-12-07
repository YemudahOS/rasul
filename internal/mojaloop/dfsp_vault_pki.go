package mojaloop

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

const dfspVaultClient = `const fs = require('node:fs');
const {vault, csr, commonName} = JSON.parse(fs.readFileSync(0, 'utf8'));
async function request(path, options = {}) {
  const response = await fetch(vault.address + '/v1/' + path, {...options, redirect:'error', signal:AbortSignal.timeout(6000)});
  if (!response.ok) throw new Error('Vault ' + path + ' returned HTTP ' + response.status);
  return response;
}
function post(path, body, token) {
  const headers = {'Content-Type':'application/json'};
  if (token) headers['X-Vault-Token'] = token;
  return request(path, {method:'POST', headers, body:JSON.stringify(body)});
}
(async () => {
  if (process.env.VAULT_ENDPOINT !== vault.address) throw new Error('Connection Manager is using a different Vault address');
  if (!csr) {
    const [root, chain] = await Promise.all([request(vault.pki + '/ca/pem'), request(vault.intermediatePKI + '/ca_chain')]);
    return {root: await root.text(), chain: await chain.text()};
  }
  const jwt = fs.readFileSync('/var/run/secrets/kubernetes.io/serviceaccount/token', 'utf8');
  const login = await post('auth/' + vault.authMount + '/login', {role:vault.authRole, jwt});
  const {auth} = await login.json();
  try {
    const issued = await post(vault.intermediatePKI + '/sign/' + vault.clientRole,
      {csr, common_name:commonName, ttl:'168h', format:'pem'}, auth.client_token);
    const {data} = await issued.json();
    return {certificate:data.certificate};
  } finally {
    await post('auth/token/revoke-self', {}, auth.client_token).catch(() => {});
  }
})().then(result => process.stdout.write(JSON.stringify(result))).catch(error => {
  process.stdout.write(JSON.stringify({error:error.message}));
});`

type dfspVaultResponse struct{ Root, Chain, Certificate, Error string }

func (c cluster) callDFSPVault(ctx context.Context, csr, commonName string) (dfspVaultResponse, error) {
	settings, err := c.vault.validate()
	if err != nil {
		return dfspVaultResponse{}, errors.New("configure Connection Manager's Vault in AMDTK first")
	}
	input, err := json.Marshal(map[string]any{"vault": settings, "csr": csr, "commonName": commonName})
	if err != nil {
		return dfspVaultResponse{}, err
	}
	out, err := c.kubectl(ctx, input, "--namespace", mcmNamespace, "exec", "-i",
		"deployment/"+mcmFullName+"-api", "--container", "connection-manager-api", "--", "node", "-e", dfspVaultClient)
	if err != nil {
		return dfspVaultResponse{}, errors.New("could not reach Vault from Connection Manager")
	}
	var result dfspVaultResponse
	if json.Unmarshal(out, &result) != nil {
		return result, errors.New("Vault returned an unreadable certificate response")
	}
	if result.Error != "" {
		return result, fmt.Errorf("Connection Manager Vault request failed: %s", result.Error)
	}
	return result, nil
}

func (c cluster) dfspVaultCA(ctx context.Context) (mcmCA, error) {
	result, err := c.callDFSPVault(ctx, "", "")
	if err != nil {
		return mcmCA{}, err
	}
	root, rootErr := certificatePEMs(result.Root)
	chain, chainErr := certificatePEMs(result.Chain)
	if rootErr != nil || chainErr != nil || len(root) != 1 || len(chain) == 0 || !root[0].IsCA || root[0].CheckSignatureFrom(root[0]) != nil {
		return mcmCA{}, errors.New("Vault did not return a valid root and signing CA chain")
	}
	ca := mcmCA{Root: result.Root}
	roots, intermediates := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root[0])
	for _, cert := range chain {
		if !cert.IsCA {
			return mcmCA{}, errors.New("Vault returned a non-CA certificate in its CA chain")
		}
		if cert.Equal(root[0]) {
			continue
		}
		ca.Chain += string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
		intermediates.AddCert(cert)
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return mcmCA{}, errors.New("the Vault signing CA does not chain to the configured Vault root")
	}
	return ca, nil
}

func (c cluster) signRealDFSPCertificate(ctx context.Context, name string, current mcmCA, enrollment mcmEnrollment, progress func(string)) (mcmCA, string, error) {
	csr, err := parseDFSPCSR(enrollment.CSR)
	if err != nil {
		return mcmCA{}, "", err
	}
	if csr.Subject.CommonName != "" {
		if name != "" && !strings.EqualFold(name, csr.Subject.CommonName) {
			return mcmCA{}, "", errors.New("the certificate name must match the existing CSR")
		}
		name = csr.Subject.CommonName
	}
	if !dnsSubdomain(strings.ToLower(name)) {
		return mcmCA{}, "", errors.New("provide a DNS name for the Hub's staging client certificate")
	}
	progress("Checking the configured Vault issuer and CA chain")
	ca, err := c.dfspVaultCA(ctx)
	if err != nil {
		return mcmCA{}, "", err
	}
	if current.Root != "" && !sameDFSPCA(current, ca) {
		return mcmCA{}, "", errors.New("this DFSP already trusts a different CA chain; review it in Connection Manager first")
	}
	if validateClientCertificate(enrollment.CSR, enrollment.Certificate, ca) == nil {
		return ca, enrollment.Certificate, nil
	}
	progress("Signing the Hub client certificate in Vault for seven days")
	result, err := c.callDFSPVault(ctx, enrollment.CSR, name)
	if err != nil {
		return mcmCA{}, "", err
	}
	certs, err := certificatePEMs(result.Certificate)
	if err != nil || len(certs) != 1 || !strings.EqualFold(certs[0].Subject.CommonName, name) {
		return mcmCA{}, "", errors.New("Vault did not issue a certificate for the requested name")
	}
	return ca, result.Certificate, nil
}
