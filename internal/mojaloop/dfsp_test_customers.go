package mojaloop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const testOracle = "rasul-test-oracle"
const testOracleChart = "als-msisdn-oracle"
const testOracleVersion = "17.2.0"
const testOracleDB = "rasul_test_oracle"

type testOracleRecord struct {
	OracleIDType, Currency string
	Endpoint               struct{ Value string }
}

func (c cluster) testOracleURL() string {
	return "http://" + testOracle + "." + c.namespace + ".svc.cluster.local"
}

func oracleHeaders() map[string]string {
	return map[string]string{
		"Accept":       "application/vnd.interoperability.participants+json;version=1",
		"Content-Type": "application/vnd.interoperability.participants+json;version=1.0",
		"Date":         time.Now().UTC().Format(http.TimeFormat),
	}
}

func (t dfspTestClient) testOracles(ctx context.Context) ([]testOracleRecord, error) {
	var records []testOracleRecord
	_, err := t.request(ctx, t.cluster.testHubTarget("account-lookup-service-admin", "account-lookup-service-admin"),
		"Read configured Account Lookup oracles", "GET", "/oracles", nil, oracleHeaders(), &records)
	return records, err
}

func (c cluster) ownedTestOracle(records []testOracleRecord, currency string) (bool, error) {
	var owned bool
	for _, oracle := range records {
		if oracle.OracleIDType != "MSISDN" || (oracle.Currency != "" && oracle.Currency != currency) {
			continue
		}
		if oracle.Endpoint.Value != c.testOracleURL() {
			return false, fmt.Errorf("the Hub already has a different MSISDN oracle for %s; use pre-provisioned test customers with that oracle", currency)
		}
		owned = true
	}
	return owned, nil
}

func (c cluster) installTestingOracle(ctx context.Context, currency string, progress func(string)) error {
	t := dfspTestClient{c, &dfspTestResult{}}
	records, err := t.testOracles(ctx)
	if err != nil {
		return err
	}
	registered, err := c.ownedTestOracle(records, currency)
	if err != nil {
		return err
	}
	releases, err := c.releases(ctx, c.namespace)
	if err != nil {
		return err
	}
	installed, err := existingRelease(releases, testOracle, testOracleChart)
	if err != nil {
		return err
	}
	if !installed {
		progress("Preparing a dedicated sandbox oracle database")
		if err := c.prepareTestOracleDatabase(ctx); err != nil {
			return err
		}
		policy := fmt.Sprintf(`apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: %s
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/instance: %s
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector: {}
      ports:
        - port: 3000
`, testOracle, testOracle)
		if _, err := c.kubectl(ctx, []byte(policy), "--namespace", c.namespace, "apply", "-f", "-"); err != nil {
			return err
		}
		progress("Installing the private Mojaloop MSISDN oracle")
		settings := fmt.Sprintf("fullnameOverride=%s,config.db_host=%s,config.db_user=%s,config.db_database=%s,config.db_secret.name=%s,config.db_secret.key=password,service.type=ClusterIP",
			testOracle, c.mcmDBHost(), testOracleDB, testOracleDB, testOracle)
		if _, err := c.helm(ctx, "install", testOracle, testOracleChart, "--repo", mojaloopRepo, "--version", testOracleVersion,
			"--namespace", c.namespace, "--set-string", settings, "--set", "ingress.enabled=false", "--atomic", "--timeout", "5m", "--hide-notes"); err != nil {
			return err
		}
	}
	if !registered {
		progress("Registering the sandbox MSISDN oracle for " + currency)
		payload := map[string]any{"oracleIdType": "MSISDN", "currency": currency, "isDefault": true,
			"endpoint": map[string]string{"value": c.testOracleURL(), "endpointType": "URL"}}
		_, writeErr := t.request(ctx, c.testHubTarget("account-lookup-service-admin", "account-lookup-service-admin"),
			"Register sandbox oracle", "POST", "/oracles", payload, oracleHeaders(), nil)
		records, err = t.testOracles(ctx)
		if err != nil {
			return errors.Join(writeErr, err)
		}
		if ok, err := c.ownedTestOracle(records, currency); !ok || err != nil {
			return errors.Join(errors.New("Account Lookup did not confirm the sandbox oracle"), writeErr, err)
		}
	}
	progress("The private MSISDN oracle is ready")
	return nil
}

func (c cluster) prepareTestOracleDatabase(ctx context.Context) error {
	args := []string{"--namespace", c.namespace}
	raw, err := c.kubectl(ctx, nil, append(args, "get", "secret", testOracle, "--ignore-not-found", "-o", "json")...)
	if err != nil {
		return errors.New("could not inspect the sandbox oracle database credential")
	}
	var secret struct {
		Metadata struct{ Labels map[string]string }
		Data     map[string][]byte
	}
	var password string
	if len(raw) == 0 {
		var bytes [32]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return err
		}
		password = hex.EncodeToString(bytes[:])
		body, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
			"metadata": map[string]any{"name": testOracle, "labels": map[string]string{managedLabel: testOracle}},
			"data":     map[string][]byte{"password": []byte(password)}})
		if _, err := c.kubectl(ctx, body, append(args, "create", "-f", "-", "-o", "name")...); err != nil {
			return errors.New("could not save the sandbox oracle database credential")
		}
	} else {
		if json.Unmarshal(raw, &secret) != nil || secret.Metadata.Labels[managedLabel] != testOracle {
			return errors.New("the sandbox oracle database Secret belongs to another application")
		}
		password = string(secret.Data["password"])
	}
	if _, err := hex.DecodeString(password); err != nil || len(password) != 64 {
		return errors.New("the sandbox oracle database credential is invalid")
	}
	sql := "CREATE DATABASE IF NOT EXISTS `" + testOracleDB + "`;\n" +
		"CREATE USER IF NOT EXISTS '" + testOracleDB + "'@'%' IDENTIFIED BY '" + password + "';\n" +
		"GRANT ALL PRIVILEGES ON `" + testOracleDB + "`.* TO '" + testOracleDB + "'@'%';\n"
	const root = `export MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$MYSQL_PWD" ] && [ -n "${MYSQL_ROOT_PASSWORD_FILE:-}" ]; then MYSQL_PWD=$(cat "$MYSQL_ROOT_PASSWORD_FILE"); fi
: "${MYSQL_PWD:?Hub MySQL root credential is missing}"
exec mysql --binary-mode --protocol=socket -u root`
	if _, err := c.kubectl(ctx, []byte(sql), append(args, "exec", "-i", "mysqldb-0", "--", "sh", "-ec", root)...); err != nil {
		return errors.New("could not prepare the isolated sandbox oracle database in Hub MySQL")
	}
	return nil
}

func (t dfspTestClient) prepareTestCustomers(ctx context.Context, req dfspTestRequest) error {
	records, err := t.testOracles(ctx)
	if err != nil {
		return err
	}
	if owned, err := t.cluster.ownedTestOracle(records, req.Currency); err != nil {
		return err
	} else if !owned {
		return errors.New("set up the private MSISDN oracle before creating test customers")
	}
	for _, customer := range []struct{ id, phone string }{{req.Payer, req.PayerPhone}, {req.Payee, req.PayeePhone}} {
		if err := t.prepareTestCustomer(ctx, customer.id, customer.phone); err != nil {
			return err
		}
	}
	t.result.Message = "Both synthetic customers are registered in their simulators and the Hub oracle."
	return nil
}

func (t dfspTestClient) prepareTestCustomer(ctx context.Context, dfsp, phone string) error {
	oracle := t.cluster.testHubTarget("account-lookup-service-admin", "account-lookup-service-admin")
	oracle.origin = t.cluster.testOracleURL()
	path := "/participants/MSISDN/" + phone
	var mapping struct{ PartyList []struct{ FspID string } }
	status, err := t.request(ctx, oracle, "Read Hub test number mapping", "GET", path, nil, nil, &mapping)
	if err != nil && status != http.StatusNotFound {
		return err
	}
	for _, party := range mapping.PartyList {
		if party.FspID != dfsp {
			return fmt.Errorf("test number %s is already mapped to %s", phone, party.FspID)
		}
	}
	backend := testSimulator(dfsp, "backend")
	const base = "/repository/parties"
	display := "Rasul test " + dfsp
	var current struct{ DisplayName, IDValue string }
	status, err = t.request(ctx, backend, "Read "+dfsp+" test customer", "GET", base+"/MSISDN/"+phone, nil, nil, &current)
	if err != nil && status != http.StatusNotFound {
		return err
	}
	if status == http.StatusNotFound || current.IDValue == "" {
		party := map[string]string{"displayName": display, "firstName": "Rasul", "middleName": "Sandbox", "lastName": dfsp,
			"dateOfBirth": "2000-01-01", "idType": "MSISDN", "idValue": phone}
		if _, err := t.request(ctx, backend, "Create "+dfsp+" synthetic customer", "POST", base, party, nil, nil); err != nil {
			return err
		}
	} else if current.DisplayName != display || current.IDValue != phone {
		return fmt.Errorf("test number %s already belongs to another customer in %s", phone, dfsp)
	}
	if len(mapping.PartyList) > 0 {
		return nil
	}
	_, err = t.request(ctx, oracle, "Map "+dfsp+" test number in Hub oracle", "POST", path,
		map[string]string{"fspId": dfsp}, nil, nil)
	return err
}
