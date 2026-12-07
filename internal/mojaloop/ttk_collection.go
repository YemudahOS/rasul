package mojaloop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const ttkScenarioBase = "/api/dfsp-testing/ttk"
const ttkScenarioPath = ttkScenarioBase + "/scenarios"
const ttkGrantLifetime = 24 * time.Hour

var ttkCollectionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,79}$`)

type ttkTestGrant struct {
	Request   dfspTestRequest
	ExpiresAt time.Time
}

type ttkCollection struct {
	Name       string        `json:"name"`
	TestCases  []ttkTestCase `json:"test_cases"`
	SaveReport bool          `json:"saveReport"`
}

type ttkTestCase struct {
	ID           int               `json:"id"`
	Name         string            `json:"name"`
	Meta         map[string]string `json:"meta"`
	FileInfo     map[string]any    `json:"fileInfo"`
	BreakOnError bool              `json:"breakOnError"`
	Requests     []map[string]any  `json:"requests"`
}

func (d *dashboard) exportTTKCollection(w http.ResponseWriter, r *http.Request) {
	var input struct {
		dfspTestRequest
		CollectionName string `json:"collectionName"`
		BothDirections bool   `json:"bothDirections"`
	}
	if !decodeRequest(w, r, &input) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Testing Toolkit collection settings"})
		return
	}
	req := input.dfspTestRequest
	req.Action = "quote"
	name := strings.TrimSpace(input.CollectionName)
	if name == "" {
		name = req.Payer + "-" + req.Payee + "-" + strings.ToLower(req.Currency) + "-smoke"
	}
	if !req.valid() || !ttkCollectionName.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "check the sandbox DFSPs, test numbers, currency, and amount. Use letters, digits, spaces, hyphens, or underscores in the collection name."})
		return
	}
	if d.publicOrigin.url == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "configure Rasul’s HTTPS dashboard URL before exporting a Toolkit collection"})
		return
	}
	if !d.testingMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "another DFSP test action is running"})
		return
	}
	defer d.testingMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := d.validateTTKPair(ctx, req); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	amount, _ := amountRat(json.Number(req.Amount))
	req.Amount = ledgerDecimal(amount)
	directions := []dfspTestRequest{req}
	if input.BothDirections {
		req.Payer, req.Payee = req.Payee, req.Payer
		req.PayerPhone, req.PayeePhone = req.PayeePhone, req.PayerPhone
		directions = append(directions, req)
	}
	collection, err := d.createTTKCollection(name, directions)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the temporary collection run permissions"})
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(name, " ", "-")+`.json"`)
	writeJSON(w, http.StatusOK, collection)
}

func (d *dashboard) validateTTKPair(ctx context.Context, req dfspTestRequest) error {
	rows, err := d.cluster.managedTestAdapters(ctx)
	if err != nil {
		return err
	}
	if !readyTestAdapter(rows, req.Payer) || !readyTestAdapter(rows, req.Payee) {
		return errors.New("select two ready Rasul-managed sandbox simulators")
	}
	return nil
}

func ttkGrantPath(dir, token string) string {
	digest := sha256.Sum256([]byte(token))
	return filepath.Join(dir, fmt.Sprintf("ttk-%x.json", digest))
}

func (d *dashboard) createTTKCollection(name string, directions []dfspTestRequest) (ttkCollection, error) {
	dir, err := d.testStateDir()
	if err != nil {
		return ttkCollection{}, err
	}
	collection := ttkCollection{Name: name, SaveReport: true}
	var paths []string
	for i, req := range directions {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return ttkCollection{}, err
		}
		token := base64.RawURLEncoding.EncodeToString(random[:])
		path := ttkGrantPath(dir, token)
		if err := writeSettings(path, ttkTestGrant{req, time.Now().UTC().Add(ttkGrantLifetime)}); err != nil {
			for _, created := range paths {
				_ = os.Remove(created)
			}
			return ttkCollection{}, err
		}
		paths = append(paths, path)
		collection.TestCases = append(collection.TestCases, newTTKTestCase(i+1, name, req, d.publicOrigin.url, token))
	}
	return collection, nil
}

func newTTKTestCase(id int, collectionName string, req dfspTestRequest, origin, token string) ttkTestCase {
	name := fmt.Sprintf("%s to %s - %s %s", req.Payer, req.Payee, req.Amount, req.Currency)
	assertions := []map[string]any{}
	for i, test := range [][2]string{
		{"Rasul returned HTTP 200", "expect(response.status).to.equal(200)"},
		{"Rasul finished all sandbox steps", `expect(response.body.error || '').to.equal('')`},
		{"Hub lookup resolved the selected payee", fmt.Sprintf("expect(response.body.lookup.payee).to.equal(%q)", req.Payee)},
		{"Quote matched the requested amount and currency", fmt.Sprintf("expect(response.body.quote.amount + ' ' + response.body.quote.currency).to.equal(%q)", req.Amount+" "+req.Currency)},
		{"Transfer reached COMMITTED", "expect(response.body.commit.status).to.equal('COMMITTED')"},
	} {
		assertions = append(assertions, map[string]any{"id": i + 1, "description": test[0], "exec": []string{test[1]}})
	}
	return ttkTestCase{ID: id, Name: name, Meta: map[string]string{"info": name}, BreakOnError: true,
		FileInfo: map[string]any{"path": strings.ReplaceAll(collectionName, " ", "-") + ".json", "labels": []string{"sandbox"}},
		Requests: []map[string]any{{
			"id": 1, "description": name, "meta": map[string]string{"info": name},
			"apiVersion": map[string]any{"majorVersion": 0, "minorVersion": 1, "type": "mojaloop_simulator"},
			"url":        origin + ttkScenarioBase, "path": "/scenarios", "operationPath": "/scenarios", "method": "post",
			"headers": map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token},
			"body":    []any{}, "scriptingEngine": "javascript", "ignoreCallbacks": true, "disabled": false,
			"scripts": map[string]any{"preRequest": map[string]any{"exec": []string{"custom.setRequestTimeout(95000)"}}},
			"tests":   map[string]any{"assertions": assertions},
		}},
	}
}

func (d *dashboard) runTTKScenario(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 43 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a Rasul collection run token is required"})
		return
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid Rasul collection run token"})
		return
	}
	var body []json.RawMessage
	if !decodeRequest(w, r, &body) || len(body) != 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the collection already defines the sandbox scenario"})
		return
	}
	dir, err := d.testStateDir()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if !d.testingMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "another Rasul DFSP test is running"})
		return
	}
	defer d.testingMu.Unlock()
	path := ttkGrantPath(dir, token)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusGone, map[string]string{"error": "this collection run was already used or expired. Export a fresh collection."})
		return
	}
	var grant ttkTestGrant
	if err != nil || json.Unmarshal(raw, &grant) != nil || !grant.Request.valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid saved collection run settings"})
		return
	}
	if !time.Now().Before(grant.ExpiresAt) {
		_ = os.Remove(path)
		writeJSON(w, http.StatusGone, map[string]string{"error": "this collection expired. Export a fresh collection."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 85*time.Second)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(90 * time.Second))
	if err := d.validateTTKPair(ctx, grant.Request); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	// Consume the grant before any transfer activity so a lost response cannot cause a resend.
	if err := os.Remove(path); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the collection run could not be claimed"})
		return
	}
	writeJSON(w, http.StatusOK, d.executeTTKScenario(ctx, grant.Request))
}

func (d *dashboard) executeTTKScenario(ctx context.Context, req dfspTestRequest) map[string]any {
	result := dfspTestResult{}
	t := dfspTestClient{d.cluster, &result}
	report := map[string]any{}
	err := func() error {
		if err := t.lookupTestPayee(ctx, req); err != nil {
			return err
		}
		report["lookup"] = map[string]string{"payee": req.Payee}
		if err := d.quoteDFSPTest(ctx, req, t); err != nil {
			return err
		}
		quote := *result.Run
		amount, err := amountRat(json.Number(quote.Amount))
		if err != nil || ledgerDecimal(amount) != req.Amount {
			return errors.New("the quote amount differs from the amount authorized by the collection")
		}
		quote.Amount = req.Amount
		report["quote"] = quote
		if err := d.finishDFSPTest(ctx, dfspTestRequest{Action: "confirm", RunID: quote.ID, Confirmed: true}, t); err != nil {
			return err
		}
		report["commit"] = result.Run
		return nil
	}()
	if err != nil {
		report["error"] = err.Error()
	}
	report["trace"] = result.Trace
	return report
}
