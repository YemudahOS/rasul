package mojaloop

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const tazamaTestSend = `
const fs = require('node:fs');
const { token, type, message } = JSON.parse(fs.readFileSync(0, 'utf8'));
fetch('http://127.0.0.1:3000/v1/evaluate/iso20022/' + type, {
  method: 'POST',
  headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
  body: JSON.stringify(message),
  signal: AbortSignal.timeout(8000),
}).then(r => console.log(r.status)).catch(() => process.exitCode = 1);`

func (d *dashboard) testTazama(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Tazama test request"})
		return
	}
	profile := d.tazamaProfile()
	d.startOperation(w, "tazama-test", "", "Starting a synthetic Tazama risk test", profile.testTransaction)
}

func (p tazamaProfile) testTransaction(ctx context.Context, progress func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	owned, err := p.installedNamespace(ctx)
	if err != nil || !owned || !p.tazamaHealthy(ctx) {
		return errors.New("install Tazama Core and wait for its monitoring API")
	}
	raw, err := os.ReadFile(filepath.Join(p.dir, "secrets.json"))
	var settings struct {
		Secrets struct {
			Auth struct{ PrivateKey string }
		}
	}
	if err != nil || json.Unmarshal(raw, &settings) != nil {
		return errors.New("could not load the local Tazama test credentials")
	}
	block, _ := pem.Decode([]byte(settings.Secrets.Auth.PrivateKey))
	if block == nil {
		return errors.New("the local Tazama signing key is unavailable")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return errors.New("the local Tazama signing key is invalid")
	}
	var id [12]byte
	rand.Read(id[:])
	reference := "rasul-" + hex.EncodeToString(id[:])
	token, err := tazamaTestToken(key, time.Now())
	if err != nil {
		return err
	}
	progress("Submitting a synthetic payment pair to Tazama · " + reference)
	for _, message := range tazamaTestMessages(reference, time.Now()) {
		input, err := json.Marshal(map[string]any{"token": token, "type": message["TxTp"], "message": message})
		if err != nil {
			return err
		}
		out, err := p.kubectl(ctx, input, "-n", p.namespace, "exec", "-i", "deployment/tms-service", "-c", "tms-service", "--", "/nodejs/bin/node", "-e", tazamaTestSend)
		if err != nil {
			return errors.New("could not send the synthetic message from the TMS pod")
		}
		if status := strings.TrimSpace(string(out)); status != "200" && status != "202" {
			return fmt.Errorf("Tazama rejected the synthetic %s message (HTTP %s)", message["TxTp"], status)
		}
	}
	progress("Tazama accepted both messages. Checking for the evaluation report.")
	query := fmt.Sprintf("SELECT 1 FROM evaluation WHERE messageid = '%s-sts' AND tenantid = 'DEFAULT' LIMIT 1;\n", reference)
	for {
		out, err := p.kubectl(ctx, []byte(query), "-n", p.namespace, "exec", "-i", "statefulset/postgresql", "-c", "postgres",
			"--", "psql", "--no-password", "-U", "postgres", "-d", "evaluation", "-tA", "-v", "ON_ERROR_STOP=1")
		if err != nil {
			return fmt.Errorf("could not check the evaluation report for %s", reference)
		}
		if strings.TrimSpace(string(out)) == "1" {
			progress("Tazama stored an evaluation report · " + reference)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Tazama accepted %s but did not store an evaluation report before the timeout", reference)
		case <-time.After(3 * time.Second):
		}
	}
}

func tazamaTestToken(key *rsa.PrivateKey, now time.Time) (string, error) {
	encode := base64.RawURLEncoding.EncodeToString
	body, err := json.Marshal(map[string]any{
		"iss": "rasul", "sub": "rasul-synthetic-test", "tenantId": "DEFAULT", "iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(),
		"claims": []string{"POST_V1_EVALUATE_ISO20022_PACS_008_001_10", "POST_V1_EVALUATE_ISO20022_PACS_002_001_12"},
	})
	if err != nil {
		return "", err
	}
	unsigned := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(body)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + encode(signature), nil
}

func tazamaTestMessages(id string, now time.Time) []map[string]any {
	stamp := now.UTC().Format(time.RFC3339Nano)
	payer, payee := "rasul-test-payer", "rasul-test-payee"
	amount := map[string]any{"Amt": 1, "Ccy": "USD"}
	agent := func(name string) map[string]any {
		return map[string]any{"FinInstnId": map[string]any{"ClrSysMmbId": map[string]string{"MmbId": name}}}
	}
	identity := func(name, scheme string) []map[string]any {
		return []map[string]any{{"Id": name, "SchmeNm": map[string]string{"Prtry": scheme}}}
	}
	party := func(name, number string) map[string]any {
		return map[string]any{
			"Nm": name, "CtctDtls": map[string]string{"MobNb": number},
			"Id": map[string]any{"PrvtId": map[string]any{
				"Othr":            identity(name, "TAZAMA_EID"),
				"DtAndPlcOfBirth": map[string]string{"BirthDt": "1990-01-01", "CityOfBirth": "Test City", "CtryOfBirth": "US"},
			}},
		}
	}
	account := func(name, number string) map[string]any {
		return map[string]any{"Nm": name, "Id": map[string]any{"Othr": identity(number, "MSISDN")}}
	}
	payerAgent, payeeAgent := agent("rasul-test-fspa"), agent("rasul-test-fspb")
	charges := map[string]any{"Amt": map[string]any{"Amt": 0, "Ccy": "USD"}, "Agt": payerAgent}
	return []map[string]any{
		{"TxTp": "pacs.008.001.10", "FIToFICstmrCdtTrf": map[string]any{
			"GrpHdr": map[string]any{"MsgId": id, "CreDtTm": stamp, "NbOfTxs": 1, "SttlmInf": map[string]string{"SttlmMtd": "CLRG"}},
			"CdtTrfTxInf": map[string]any{
				"PmtId": map[string]string{"InstrId": id, "EndToEndId": id}, "IntrBkSttlmAmt": map[string]any{"Amt": amount},
				"InstdAmt": map[string]any{"Amt": amount}, "ChrgBr": "DEBT", "ChrgsInf": charges,
				"InitgPty": party(payer, "+12025550101"), "Dbtr": party(payer, "+12025550101"), "Cdtr": party(payee, "+12025550102"),
				"DbtrAcct": account(payer, "+12025550101"), "CdtrAcct": account(payee, "+12025550102"),
				"DbtrAgt": payerAgent, "CdtrAgt": payeeAgent, "Purp": map[string]string{"Cd": "MP2P"},
			},
			"RgltryRptg": map[string]any{"Dtls": map[string]string{"Tp": "BALANCE OF PAYMENTS", "Cd": "100"}},
			"RmtInf":     map[string]string{"Ustrd": "Rasul synthetic test"},
			"SplmtryData": map[string]any{"Envlp": map[string]any{"Doc": map[string]any{
				"Xprtn":    now.Add(time.Minute).UTC().Format(time.RFC3339Nano),
				"InitgPty": map[string]any{"Glctn": map[string]string{"Lat": "0", "Long": "0"}},
			}}},
		}},
		{"TxTp": "pacs.002.001.12", "FIToFIPmtSts": map[string]any{
			"GrpHdr": map[string]string{"MsgId": id + "-sts", "CreDtTm": stamp},
			"TxInfAndSts": map[string]any{
				"OrgnlInstrId": id, "OrgnlEndToEndId": id, "TxSts": "ACCC", "ChrgsInf": []map[string]any{charges},
				"AccptncDtTm": stamp, "InstgAgt": payerAgent, "InstdAgt": payeeAgent,
			},
		}},
	}
}
