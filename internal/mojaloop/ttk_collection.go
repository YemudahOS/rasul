package mojaloop

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var ttkCollectionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,79}$`)
var ttkTestMSISDN = regexp.MustCompile(`^[1-9][0-9]{0,14}$`)

type ttkCollectionRequest struct {
	Template, CollectionName             string
	Payer, Payee, PayerPhone, PayeePhone string
	Currency, Amount                     string
	PartyURL, QuoteURL, TransferURL      string
}

type ttkCollection struct {
	Name       string        `json:"name"`
	TestCases  []ttkTestCase `json:"test_cases"`
	SaveReport bool          `json:"saveReport"`
}

type ttkTestCase struct {
	BreakOnError bool              `json:"breakOnError"`
	ID           int               `json:"id"`
	Name         string            `json:"name"`
	Meta         map[string]string `json:"meta"`
	FileInfo     map[string]any    `json:"fileInfo"`
	Options      map[string]bool   `json:"options"`
	Requests     []map[string]any  `json:"requests"`
}

func (c cluster) ttkServiceURLs() map[string]string {
	return map[string]string{
		"partyURL":    "http://" + c.switchService("account-lookup-service"),
		"quoteURL":    "http://" + c.switchService("quoting-service"),
		"transferURL": "http://" + c.switchService("ml-api-adapter-service"),
	}
}

func ttkServiceURL(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" ||
		strings.ContainsAny(value, "{}#") || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return ""
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !strings.HasSuffix(u.Hostname(), ".svc.cluster.local")) {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (d *dashboard) exportTTKCollection(w http.ResponseWriter, r *http.Request) {
	var req ttkCollectionRequest
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Testing Toolkit collection settings"})
		return
	}
	switch req.Template {
	case "party-lookup", "quote", "transfer":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select Party lookup, Quote, or End-to-end transfer"})
		return
	}
	if !dfspID.MatchString(req.Payer) || !dfspID.MatchString(req.Payee) || req.Payer == req.Payee || !ttkTestMSISDN.MatchString(req.PayeePhone) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter different Toolkit sender and recipient DFSP IDs and a valid recipient test MSISDN"})
		return
	}
	if req.Template != "party-lookup" {
		if !ttkTestMSISDN.MatchString(req.PayerPhone) || req.PayerPhone == req.PayeePhone || !ledgerCurrency.MatchString(req.Currency) || !validTestAmount(req.Amount) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a different sender test MSISDN, a three-letter currency, and a positive test amount"})
			return
		}
		amount, _ := amountRat(json.Number(req.Amount))
		req.Amount = ledgerDecimal(amount)
	}
	defaults := d.cluster.ttkServiceURLs()
	req.PartyURL = ttkServiceURL(req.PartyURL, defaults["partyURL"])
	req.QuoteURL = ttkServiceURL(req.QuoteURL, defaults["quoteURL"])
	req.TransferURL = ttkServiceURL(req.TransferURL, defaults["transferURL"])
	if req.PartyURL == "" || (req.Template != "party-lookup" && req.QuoteURL == "") || (req.Template == "transfer" && req.TransferURL == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a sandbox Hub HTTPS origin or an internal Kubernetes service origin for each request"})
		return
	}
	name := strings.TrimSpace(req.CollectionName)
	if name == "" {
		name = req.Payer + "-" + req.Payee + "-" + req.Template
	}
	if !ttkCollectionName.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use up to 80 letters, digits, spaces, hyphens, or underscores in the collection name"})
		return
	}
	filename := strings.ReplaceAll(name, " ", "-") + ".json"
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	writeJSON(w, http.StatusOK, nativeTTKCollection(name, filename, req))
}

func nativeTTKCollection(name, filename string, req ttkCollectionRequest) ttkCollection {
	lookup := ttkRequest("lookup", "Look up the recipient", "Resolve the test MSISDN through the Hub and verify the recipient DFSP.", req.PartyURL,
		"get", "parties", "/parties/{Type}/{ID}", req.Payer, "",
		[2]string{"Lookup resolved the selected DFSP", "expect(callback.body.party.partyIdInfo.fspId).to.equal(" + jsString(req.Payee) + ")"},
		[2]string{"Lookup returned the requested MSISDN", "expect(callback.body.party.partyIdInfo.partyIdentifier).to.equal(" + jsString(req.PayeePhone) + ")"})
	lookup["path"] = "/parties/MSISDN/" + req.PayeePhone
	lookup["params"] = map[string]string{"Type": "MSISDN", "ID": req.PayeePhone}
	testCase := ttkTestCase{
		ID: 1, Name: name, BreakOnError: true, Meta: map[string]string{"info": "Sandbox FSPIOP " + req.Template},
		FileInfo: map[string]any{"path": filename, "labels": []string{"sandbox", "fspiop"}},
		Options:  map[string]bool{"breakOnError": true}, Requests: []map[string]any{lookup},
	}
	if req.Template != "party-lookup" {
		const recipient = "{$prev.lookup.callback.body.party.partyIdInfo.fspId}"
		quote := ttkRequest("quote", "Request a quote", "Ask the recipient DFSP for the payment amount and fees.", req.QuoteURL,
			"post", "quotes", "/quotes", req.Payer, recipient,
			[2]string{"Quote uses the selected currency", "expect(callback.body.transferAmount.currency).to.equal(" + jsString(req.Currency) + ")"},
			[2]string{"Quote supplies the ILP packet, condition, and expiration", "for (const field of ['ilpPacket', 'condition', 'expiration']) expect(callback.body[field]).to.be.a('string').and.not.be.empty"})
		quote["body"] = map[string]any{
			"quoteId": "{$function.generic.generateUUID}", "transactionId": "{$function.generic.generateUUID}",
			"payer": ttkParty(req.Payer, req.PayerPhone), "payee": ttkParty(recipient, req.PayeePhone),
			"amountType": "RECEIVE", "amount": map[string]string{"amount": req.Amount, "currency": req.Currency},
			"transactionType": map[string]string{"scenario": "TRANSFER", "initiator": "PAYER", "initiatorType": "CONSUMER"},
		}
		testCase.Requests = append(testCase.Requests, quote)
		if req.Template == "transfer" {
			transfer := ttkRequest("transfer", "Submit the transfer", "Use the accepted quote to submit a sandbox payment and verify its final state.", req.TransferURL,
				"post", "transfers", "/transfers", req.Payer, recipient,
				[2]string{"Transfer reached COMMITTED", "expect(callback.body.transferState).to.equal('COMMITTED')"})
			transfer["body"] = map[string]any{
				"transferId": "{$prev.quote.request.body.transactionId}", "payerFsp": req.Payer, "payeeFsp": recipient,
				"amount":     map[string]string{"amount": "{$prev.quote.callback.body.transferAmount.amount}", "currency": "{$prev.quote.callback.body.transferAmount.currency}"},
				"expiration": "{$prev.quote.callback.body.expiration}", "ilpPacket": "{$prev.quote.callback.body.ilpPacket}",
				"condition": "{$prev.quote.callback.body.condition}",
			}
			testCase.Requests = append(testCase.Requests, transfer)
		}
	}
	return ttkCollection{Name: name, TestCases: []ttkTestCase{testCase}, SaveReport: true}
}

func ttkParty(dfsp, phone string) map[string]map[string]string {
	return map[string]map[string]string{"partyIdInfo": {"partyIdType": "MSISDN", "partyIdentifier": phone, "fspId": dfsp}}
}

func ttkRequest(id, title, description, origin, method, resource, path, source, destination string, checks ...[2]string) map[string]any {
	mediaType := "application/vnd.interoperability." + resource + "+json;version="
	accept, content := "1.1", "1.1"
	// Match the media types used by the Mojaloop Hub golden-path suite.
	switch resource {
	case "quotes":
		accept, content = "1.0", "1.0"
	case "transfers":
		accept = "1.0"
	}
	headers := map[string]string{
		"Accept": mediaType + accept, "Content-Type": mediaType + content,
		"Date": "{$function.generic.curDate}", "FSPIOP-Source": source,
	}
	if destination != "" {
		headers["FSPIOP-Destination"] = destination
	}
	checks = append([][2]string{
		{"Hub accepted the request", "expect(response.status).to.equal(202)"},
		{"Callback was routed to the Toolkit sender", "expect(callback.headers['fspiop-destination']).to.equal(" + jsString(source) + ")"},
	}, checks...)
	assertions := make([]map[string]any, 0, len(checks))
	for i, check := range checks {
		assertions = append(assertions, map[string]any{"id": i + 1, "description": check[0], "exec": []string{check[1]}})
	}
	return map[string]any{
		"id": id, "description": title, "meta": map[string]string{"info": description},
		"apiVersion": map[string]any{"majorVersion": 1, "minorVersion": 1, "type": "fspiop", "asynchronous": true},
		"url":        origin, "path": path, "operationPath": path, "method": method, "headers": headers,
		"scriptingEngine": "javascript", "ignoreCallbacks": false, "disabled": false,
		"tests": map[string]any{"assertions": assertions},
	}
}

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
