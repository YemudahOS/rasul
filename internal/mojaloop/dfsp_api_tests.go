package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var testFeatureServices = map[string]string{
	"settlement-windows": "centralsettlement-service",
	"bulk-quote":         "bulk-api-adapter-service",
	"request-to-pay":     "transaction-requests-service",
}

func (c cluster) testFeatures(ctx context.Context) (map[string]bool, error) {
	names := make([]string, 0, len(testFeatureServices))
	for _, suffix := range testFeatureServices {
		names = append(names, c.switchRelease+"-"+suffix)
	}
	services, err := c.serviceNames(ctx, c.namespace, names...)
	if err != nil {
		return nil, err
	}
	features := make(map[string]bool, len(testFeatureServices))
	for action, suffix := range testFeatureServices {
		features[action] = services[c.switchRelease+"-"+suffix]
	}
	return features, nil
}

func (t dfspTestClient) checkTestPair(ctx context.Context, req dfspTestRequest) error {
	for _, id := range []string{req.Payer, req.Payee} {
		switch req.Action {
		case "adapter-health":
			if _, err := t.request(ctx, testSimulator(id, "scheme-adapter"), "Check "+id+" adapter", "GET", "/", nil, nil, nil); err != nil {
				return err
			}
		case "callbacks":
			if err := t.checkCallbacks(ctx, id); err != nil {
				return err
			}
		case "accounts":
			account, err := t.account(ctx, id, req.Currency)
			if err != nil {
				return err
			}
			t.result.Accounts = append(t.result.Accounts, account)
		}
	}
	t.result.Message = map[string]string{
		"adapter-health": "Both sandbox adapters responded successfully.",
		"callbacks":      "Both DFSPs have the expected sandbox callback addresses.",
		"accounts":       "Both DFSPs have active position and settlement accounts and a net debit cap.",
	}[req.Action]
	return nil
}

func (t dfspTestClient) unknownTestParty(ctx context.Context, req dfspTestRequest) error {
	status, err := t.request(ctx, testSimulator(req.Payer, "scheme-adapter"), "Look up an unregistered test number",
		"GET", "/parties/MSISDN/"+req.UnknownPhone, nil, nil, nil)
	if status == 0 {
		return err
	}
	last := t.result.Trace[len(t.result.Trace)-1]
	var result struct {
		ErrorInformation struct{ ErrorCode string }
	}
	if status == 404 && json.Unmarshal(last.Response, &result) == nil && result.ErrorInformation.ErrorCode == "3204" {
		t.result.Message = "The Hub returned the expected Party not found error (3204)."
		return nil
	}
	return fmt.Errorf("expected Mojaloop Party not found (3204) for %s, received HTTP %d", req.UnknownPhone, status)
}

func (t dfspTestClient) runOptionalTest(ctx context.Context, req dfspTestRequest) error {
	features, err := t.cluster.testFeatures(ctx)
	if err != nil {
		return fmt.Errorf("check enabled Hub services: %w", err)
	}
	if !features[req.Action] {
		return fmt.Errorf("the Hub service %s is unavailable", testFeatureServices[req.Action])
	}
	switch req.Action {
	case "settlement-windows":
		target := t.cluster.testHubTarget("centralledger-service", "centralledger-service")
		target.origin = "http://" + t.cluster.switchService("centralsettlement-service")
		var windows []json.RawMessage
		if _, err := t.request(ctx, target, "List settlement windows", "GET", "/v2/settlementWindows?currency="+req.Currency, nil, nil, &windows); err != nil {
			return err
		}
		if windows == nil {
			return errors.New("settlement did not return a list of windows")
		}
		t.result.Message = fmt.Sprintf("Settlement returned %d window(s) for %s.", len(windows), req.Currency)
		return nil
	case "bulk-quote":
		return t.bulkQuote(ctx, req)
	case "request-to-pay":
		return t.requestToPay(ctx, req)
	}
	return errors.New("unsupported optional test")
}

func testParty(id, number string) map[string]string {
	party := map[string]string{"idType": "MSISDN", "idValue": number}
	if id != "" {
		party["fspId"] = id
	}
	return party
}

func (t dfspTestClient) bulkQuote(ctx context.Context, req dfspTestRequest) error {
	if err := t.lookupTestPayee(ctx, req); err != nil {
		return err
	}
	ref, err := testID()
	if err != nil {
		return err
	}
	individual := make([]map[string]any, 0, 2)
	expected := make(map[string]bool, 2)
	for range 2 {
		id, err := testID()
		if err != nil {
			return err
		}
		expected[id] = true
		individual = append(individual, map[string]any{
			"quoteId": id, "to": testParty(req.Payee, req.PayeePhone), "amountType": "SEND",
			"amount": req.Amount, "currency": req.Currency, "transactionType": "TRANSFER",
		})
	}
	body := map[string]any{"homeTransactionId": ref, "from": testParty(req.Payer, req.PayerPhone), "individualQuotes": individual}
	var response struct {
		BulkQuoteID, CurrentState string
		IndividualQuoteResults    []struct {
			QuoteID        string
			TransferAmount struct{ Amount, Currency string }
		}
	}
	if _, err := t.request(ctx, testSimulator(req.Payer, "scheme-adapter"), "Request a bulk quote", "POST", "/bulkQuotes", body, nil, &response); err != nil {
		return err
	}
	t.result.CorrelationID = response.BulkQuoteID
	if response.CurrentState != "COMPLETED" || !testingUUID.MatchString(response.BulkQuoteID) || len(response.IndividualQuoteResults) != len(expected) {
		return errors.New("the adapter did not return a completed bulk quote with two results")
	}
	for _, quote := range response.IndividualQuoteResults {
		if !expected[quote.QuoteID] || quote.TransferAmount.Currency != req.Currency || !validTestAmount(quote.TransferAmount.Amount) {
			return errors.New("a bulk quote result was missing or returned an invalid amount or currency")
		}
		delete(expected, quote.QuoteID)
	}
	t.result.Message = "The bulk quote returned both requested prices."
	return nil
}

func (t dfspTestClient) requestToPay(ctx context.Context, req dfspTestRequest) error {
	reverse := req
	reverse.Payer, reverse.Payee = req.Payee, req.Payer
	reverse.PayerPhone, reverse.PayeePhone = req.PayeePhone, req.PayerPhone
	if err := t.lookupTestPayee(ctx, reverse); err != nil {
		return err
	}
	ref, err := testID()
	if err != nil {
		return err
	}
	var response struct {
		TransactionRequestID, CurrentState string
		To                                 struct{ FspID, IDValue string }
		TransactionRequestResponse         struct {
			Body struct{ TransactionRequestState string }
		}
	}
	adapter := testSimulator(req.Payee, "scheme-adapter")
	body := map[string]any{
		"homeTransactionId": ref, "from": testParty(req.Payee, req.PayeePhone), "to": testParty("", req.PayerPhone),
		"amount": req.Amount, "currency": req.Currency, "amountType": "SEND", "scenario": "PAYMENT",
		"initiator": "PAYEE", "initiatorType": "CONSUMER",
	}
	if _, err := t.request(ctx, adapter, "Start a sandbox request to pay", "POST", "/requestToPay", body, nil, &response); err != nil {
		return err
	}
	id := response.TransactionRequestID
	if !testingUUID.MatchString(id) || response.To.FspID != req.Payer || response.To.IDValue != req.PayerPhone {
		return errors.New("the request-to-pay adapter did not resolve the selected sandbox payer")
	}
	t.result.CorrelationID = id
	if response.CurrentState == "WAITING_FOR_PARTY_ACCEPTANCE" {
		response.CurrentState = ""
		response.TransactionRequestResponse.Body.TransactionRequestState = ""
		if _, err := t.request(ctx, adapter, "Send the request to the verified payer", "PUT", "/requestToPay/"+id,
			map[string]bool{"acceptParty": true}, nil, &response); err != nil {
			return err
		}
	}
	state := response.TransactionRequestResponse.Body.TransactionRequestState
	switch state {
	case "RECEIVED", "PENDING", "ACCEPTED":
		if response.CurrentState == "COMPLETED" && response.TransactionRequestID == id {
			t.result.Message = "The payer delivered a request-to-pay callback with state " + state + "."
			return nil
		}
	}
	return fmt.Errorf("expected a successful request-to-pay callback, received state %q", state)
}
