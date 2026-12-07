package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

var testingPhone = regexp.MustCompile(`^120255501[0-9]{2}$`)
var testingAmount = regexp.MustCompile(`^(?:0|[1-9][0-9]{0,3})(?:\.[0-9]{1,4})?$`)
var testingUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func validTestAmount(value string) bool {
	return testingAmount.MatchString(value) && strings.Trim(value, "0.") != ""
}

type dfspTestRequest struct {
	Action, Payer, Payee, Currency, PayerPhone, PayeePhone, Amount, RunID string
	UnknownPhone                                                          string
	Confirmed                                                             bool
}

type testAPITrace struct {
	Name     string          `json:"name"`
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	Request  any             `json:"request,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
	Status   int             `json:"status"`
	Millis   int64           `json:"milliseconds"`
}

type dfspTestResult struct {
	Message       string         `json:"message"`
	Error         string         `json:"error,omitempty"`
	Trace         []testAPITrace `json:"trace,omitempty"`
	Accounts      []testAccount  `json:"accounts,omitempty"`
	Run           *dfspTestRun   `json:"run,omitempty"`
	CorrelationID string         `json:"correlationId,omitempty"`
}

type dfspTestClient struct {
	cluster cluster
	result  *dfspTestResult
}

type testTarget struct{ namespace, workload, container, origin string }

func testSimulator(id, container string) testTarget {
	base := dfspRelease + "-sim-" + id
	if container == "backend" {
		return testTarget{"dfsp-" + id, base + "-backend", "backend", "http://127.0.0.1:3003"}
	}
	return testTarget{"dfsp-" + id, base + "-scheme-adapter", "scheme-adapter", "http://127.0.0.1:4001"}
}

func (c cluster) testHubTarget(component, container string) testTarget {
	return testTarget{c.namespace, c.switchRelease + "-" + component, container, "http://" + c.switchService(component)}
}

const testNodeRequest = `const fs=require('node:fs');
const q=JSON.parse(fs.readFileSync(0,'utf8'));
(async()=>{
  if(q.review && process.env.AUTO_ACCEPT_QUOTES !== 'false') {
    console.log(JSON.stringify({status:409,body:{error:'The payer adapter must require explicit quote acceptance'}}));return;
  }
  const opts={method:q.method,headers:q.headers,signal:AbortSignal.timeout(35000),redirect:'error'};
  if(q.body!==null) opts.body=JSON.stringify(q.body);
  const res=await fetch(q.origin+q.path,opts);
  const reader=res.body?.getReader();
  const chunks=[];let size=0;
  if(reader) for (;;) {const {done,value}=await reader.read();if(done)break;size+=value.length;
    if(size>131072){await reader.cancel();throw new Error('Response exceeds the test limit');}chunks.push(Buffer.from(value));}
  const raw=Buffer.concat(chunks).toString();let body;
  try{body=JSON.parse(raw);}catch{body=raw||null;}
  process.stdout.write(JSON.stringify({status:res.status,body}));
})().catch(e=>{process.stdout.write(JSON.stringify({status:0,body:{error:e.message}}));});`

func (t dfspTestClient) request(ctx context.Context, target testTarget, label, method, path string, body any, headers map[string]string, output any) (int, error) {
	if headers == nil {
		headers = map[string]string{"Accept": "application/json", "Content-Type": "application/json"}
	}
	input, err := json.Marshal(map[string]any{
		"origin": target.origin, "method": method, "path": path, "headers": headers, "body": body,
		"review": target.container == "scheme-adapter" && method != "GET" && (path == "/transfers" || strings.HasPrefix(path, "/transfers/")),
	})
	if err != nil {
		return 0, err
	}
	execCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	start := time.Now()
	// Keep the kubectl timeout out of the tunneled request. The Go and Node contexts bound the call.
	out, err := t.cluster.kubectl(execCtx, input, "--request-timeout=0", "--namespace", target.namespace,
		"exec", "-i", "deployment/"+target.workload, "--container", target.container, "--", "node", "-e", testNodeRequest)
	trace := testAPITrace{Name: label, Method: method, Path: path, Request: body, Millis: time.Since(start).Milliseconds()}
	defer func() { t.result.Trace = append(t.result.Trace, trace) }()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", label, err)
	}
	var response struct {
		Status int
		Body   json.RawMessage
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return 0, fmt.Errorf("%s returned an unreadable response", label)
	}
	trace.Status, trace.Response = response.Status, response.Body
	if response.Status < 200 || response.Status >= 300 {
		if response.Status == 0 {
			return 0, fmt.Errorf("%s did not return an HTTP response", label)
		}
		return response.Status, fmt.Errorf("%s returned HTTP %d", label, response.Status)
	}
	if output != nil && json.Unmarshal(response.Body, output) != nil {
		return response.Status, fmt.Errorf("%s returned unexpected data", label)
	}
	return response.Status, nil
}

func (t dfspTestClient) ledger(ctx context.Context, label, method, path string, body, output any) error {
	_, err := t.request(ctx, t.cluster.testHubTarget("centralledger-service", "centralledger-service"), label, method, path, body, nil, output)
	return err
}

func (c cluster) managedTestAdapters(ctx context.Context) ([]dfspAdapter, error) {
	adapters, err := c.adapters(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(adapters, func(row dfspAdapter) bool {
		return row.Backend != "simulator" || !row.Removable
	}), nil
}

func (d *dashboard) dfspTestingInventory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	rows, err := d.cluster.managedTestAdapters(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	features, _ := d.cluster.testFeatures(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"adapters": rows, "toolkitURL": d.environment().ToolkitURL, "features": features})
}

func readyTestAdapter(rows []dfspAdapter, id string) bool {
	return slices.ContainsFunc(rows, func(row dfspAdapter) bool { return row.DFSP == id && row.Desired > 0 && row.Ready == row.Desired })
}

func (d *dashboard) dfspTesting(w http.ResponseWriter, r *http.Request) {
	var req dfspTestRequest
	if !decodeRequest(w, r, &req) || !req.valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "check the selected sandbox simulators, LRD or other ISO currency, test numbers, and confirmation"})
		return
	}
	if !d.testingMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "another DFSP test action is running"})
		return
	}
	defer d.testingMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(95 * time.Second))
	if validTestAmount(req.Amount) {
		amount, _ := amountRat(json.Number(req.Amount))
		req.Amount = ledgerDecimal(amount)
	}
	if req.RunID != "" {
		run, err := d.readDFSPTestRun(req.RunID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "this transfer run is unavailable in AMDTK"})
			return
		}
		req.Payer, req.Payee, req.Currency = run.Payer, run.Payee, run.Currency
	}
	if req.Action != "settlement-windows" {
		rows, err := d.cluster.managedTestAdapters(ctx)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		if !readyTestAdapter(rows, req.Payer) || !readyTestAdapter(rows, req.Payee) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "select two ready AMDTK-managed sandbox simulators"})
			return
		}
	}
	if req.Action == "install-oracle" {
		d.startOperation(w, "dfsp-testing-oracle", "", "Checking sandbox Account Lookup Oracle", func(ctx context.Context, progress func(string)) error {
			return d.cluster.installTestingOracle(ctx, req.Currency, progress)
		})
		return
	}
	result := dfspTestResult{}
	t := dfspTestClient{d.cluster, &result}
	if err := d.runDFSPTestAction(ctx, req, t); err != nil {
		result.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, result)
}

func (req dfspTestRequest) valid() bool {
	if req.Action == "confirm" || req.Action == "transfer-status" {
		return testingUUID.MatchString(req.RunID) && (req.Action != "confirm" || req.Confirmed)
	}
	if req.Action == "settlement-windows" {
		return req.RunID == "" && ledgerCurrency.MatchString(req.Currency)
	}
	if req.RunID != "" || !dfspID.MatchString(req.Payer) || !dfspID.MatchString(req.Payee) || req.Payer == req.Payee || !ledgerCurrency.MatchString(req.Currency) {
		return false
	}
	phones := testingPhone.MatchString(req.PayerPhone) && testingPhone.MatchString(req.PayeePhone) && req.PayerPhone != req.PayeePhone
	switch req.Action {
	case "check", "adapter-health", "callbacks", "accounts":
		return true
	case "install-oracle":
		return req.Confirmed
	case "prepare":
		return phones && req.Confirmed
	case "lookup":
		return phones
	case "unknown-party":
		return testingPhone.MatchString(req.UnknownPhone) && req.UnknownPhone != req.PayeePhone && req.UnknownPhone != req.PayerPhone
	case "quote", "payment-flow", "bulk-quote":
		return phones && validTestAmount(req.Amount)
	case "request-to-pay":
		return phones && validTestAmount(req.Amount) && req.Confirmed
	case "fund":
		return req.Confirmed && validTestAmount(req.Amount)
	default:
		return false
	}
}

func (d *dashboard) runDFSPTestAction(ctx context.Context, req dfspTestRequest, t dfspTestClient) error {
	switch req.Action {
	case "check":
		return t.check(ctx, req)
	case "adapter-health", "callbacks", "accounts":
		return t.checkTestPair(ctx, req)
	case "unknown-party":
		return t.unknownTestParty(ctx, req)
	case "settlement-windows", "bulk-quote", "request-to-pay":
		return t.runOptionalTest(ctx, req)
	case "payment-flow":
		if err := t.check(ctx, req); err != nil {
			return err
		}
		if err := t.lookupTestPayee(ctx, req); err != nil {
			return err
		}
		return d.quoteDFSPTest(ctx, req, t)
	case "prepare":
		return t.prepareTestCustomers(ctx, req)
	case "fund":
		return d.fundDFSPTest(ctx, req, t)
	case "lookup":
		return t.lookupTestPayee(ctx, req)
	case "quote":
		return d.quoteDFSPTest(ctx, req, t)
	case "confirm", "transfer-status":
		return d.finishDFSPTest(ctx, req, t)
	}
	return errors.New("unsupported DFSP test action")
}
