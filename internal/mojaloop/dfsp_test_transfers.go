package mojaloop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type dfspTestRun struct {
	ID        string     `json:"id"`
	Payer     string     `json:"payer"`
	Payee     string     `json:"payee"`
	Currency  string     `json:"currency"`
	Amount    string     `json:"amount"`
	Fee       *testMoney `json:"fee,omitempty"`
	Receive   *testMoney `json:"receive,omitempty"`
	Status    string     `json:"status"`
	ExpiresAt time.Time  `json:"expiresAt"`
	UpdatedAt time.Time  `json:"updatedAt,omitempty"`
}

type testMoney struct {
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
}

type outboundTestTransfer struct {
	TransferID, CurrentState, QuoteResponseSource string
	To                                            struct{ FspID string }
	QuoteResponse                                 struct {
		Body struct {
			Expiration                      time.Time
			TransferAmount                  testMoney
			PayeeFspFee, PayeeReceiveAmount *testMoney
		}
	}
	Fulfil struct {
		Body          struct{ TransferState string }
		TransferState string
	}
}

func testID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}

func (d *dashboard) readDFSPTestRun(id string) (*dfspTestRun, error) {
	dir, err := d.testStateDir()
	if err != nil {
		return nil, err
	}
	if !testingUUID.MatchString(id) {
		return nil, errors.New("invalid transfer run ID")
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return nil, err
	}
	var run dfspTestRun
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, err
	}
	if run.ID != id || !dfspID.MatchString(run.Payer) || !dfspID.MatchString(run.Payee) || run.Payer == run.Payee ||
		!ledgerCurrency.MatchString(run.Currency) || !validTestAmount(run.Amount) {
		return nil, errors.New("invalid saved transfer run")
	}
	return &run, nil
}

func (d *dashboard) saveDFSPTestRun(run *dfspTestRun) error {
	dir, err := d.testStateDir()
	if err != nil {
		return err
	}
	if !testingUUID.MatchString(run.ID) {
		return errors.New("invalid transfer run ID")
	}
	run.UpdatedAt = time.Now().UTC()
	return writeSettings(filepath.Join(dir, run.ID+".json"), run)
}

func (d *dashboard) dfspTestingRuns(w http.ResponseWriter, _ *http.Request) {
	dir, err := d.testStateDir()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read saved DFSP test runs"})
		return
	}
	runs := []dfspTestRun{}
	for _, file := range files {
		id, hasSuffix := strings.CutSuffix(file.Name(), ".json")
		if file.IsDir() || !hasSuffix || !testingUUID.MatchString(id) {
			continue
		}
		run, err := d.readDFSPTestRun(id)
		if err != nil {
			continue
		}
		if run.UpdatedAt.IsZero() {
			if info, err := file.Info(); err == nil {
				run.UpdatedAt = info.ModTime()
			}
		}
		if run.Status == "QUOTED" && !time.Now().Before(run.ExpiresAt) {
			run.Status = "EXPIRED"
		}
		runs = append(runs, *run)
	}
	slices.SortFunc(runs, func(a, b dfspTestRun) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	writeJSON(w, http.StatusOK, runs[:min(len(runs), 20)])
}

func (t dfspTestClient) lookupTestPayee(ctx context.Context, req dfspTestRequest) error {
	var response struct {
		Party struct {
			Body struct {
				Party struct {
					PartyIDInfo struct{ FspID, PartyIdentifier string }
				}
				PartyIDInfo struct{ FspID, PartyIdentifier string }
			}
		}
	}
	if _, err := t.request(ctx, testSimulator(req.Payer, "scheme-adapter"), "Look up the payee through the Hub", "GET", "/parties/MSISDN/"+req.PayeePhone, nil, nil, &response); err != nil {
		return err
	}
	party := response.Party.Body.Party.PartyIDInfo
	if party.FspID == "" {
		party = response.Party.Body.PartyIDInfo
	}
	if party.FspID != req.Payee || party.PartyIdentifier != req.PayeePhone {
		return fmt.Errorf("Hub lookup did not resolve %s to the selected payee %s", req.PayeePhone, req.Payee)
	}
	t.result.Message = "The Hub resolved the test customer to " + req.Payee + "."
	return nil
}

func (d *dashboard) quoteDFSPTest(ctx context.Context, req dfspTestRequest, t dfspTestClient) error {
	if _, err := d.testStateDir(); err != nil {
		return err
	}
	var payerCustomer struct{ IDValue string }
	if _, err := t.request(ctx, testSimulator(req.Payer, "backend"), "Verify the payer test customer", "GET",
		"/repository/parties/MSISDN/"+req.PayerPhone, nil, nil, &payerCustomer); err != nil {
		return err
	}
	if payerCustomer.IDValue != req.PayerPhone {
		return errors.New("register this payer test customer before requesting a quote")
	}
	ref, err := testID()
	if err != nil {
		return err
	}
	adapter := testSimulator(req.Payer, "scheme-adapter")
	payload := map[string]any{
		"from":       map[string]string{"idType": "MSISDN", "idValue": req.PayerPhone, "fspId": req.Payer},
		"to":         map[string]string{"idType": "MSISDN", "idValue": req.PayeePhone},
		"amountType": "SEND", "amount": req.Amount, "currency": req.Currency,
		"transactionType": "TRANSFER", "initiatorType": "CONSUMER", "homeTransactionId": ref,
		"note": "AMDTK DFSP sandbox transfer",
	}
	var quote outboundTestTransfer
	if _, err := t.request(ctx, adapter, "Resolve and prepare a test transfer", "POST", "/transfers", payload, nil, &quote); err != nil {
		return err
	}
	if !testingUUID.MatchString(quote.TransferID) || quote.To.FspID != req.Payee {
		return errors.New("the adapter did not resolve the selected sandbox payee")
	}
	id := quote.TransferID
	if quote.CurrentState == "WAITING_FOR_PARTY_ACCEPTANCE" {
		quote = outboundTestTransfer{}
		if _, err := t.request(ctx, adapter, "Accept the verified payee and request a quote", "PUT", "/transfers/"+id, map[string]bool{"acceptParty": true}, nil, &quote); err != nil {
			return err
		}
	}
	if quote.TransferID != id || quote.CurrentState != "WAITING_FOR_QUOTE_ACCEPTANCE" || quote.To.FspID != req.Payee ||
		(quote.QuoteResponseSource != "" && quote.QuoteResponseSource != req.Payee) {
		return errors.New("the adapter did not return a reviewable quote from the selected payee")
	}
	amount := quote.QuoteResponse.Body.TransferAmount
	if amount.Currency != req.Currency || !validTestAmount(amount.Amount) {
		return errors.New("the quote returned an invalid amount or a different currency")
	}
	expires := quote.QuoteResponse.Body.Expiration
	if expires.IsZero() {
		expires = time.Now().Add(2 * time.Minute)
	}
	if !time.Now().Before(expires) {
		return errors.New("the quote has already expired")
	}
	run := &dfspTestRun{ID: id, Payer: req.Payer, Payee: req.Payee, Currency: req.Currency,
		Amount: amount.Amount, Fee: quote.QuoteResponse.Body.PayeeFspFee, Receive: quote.QuoteResponse.Body.PayeeReceiveAmount,
		Status: "QUOTED", ExpiresAt: expires}
	if err := d.saveDFSPTestRun(run); err != nil {
		return err
	}
	t.result.Run = run
	t.result.Message = "The quote is ready for review."
	return nil
}

func (d *dashboard) finishDFSPTest(ctx context.Context, req dfspTestRequest, t dfspTestClient) error {
	run, err := d.readDFSPTestRun(req.RunID)
	if err != nil {
		return err
	}
	t.result.Run = run
	adapter := testSimulator(run.Payer, "scheme-adapter")
	path := "/transfers/" + run.ID
	var transfer outboundTestTransfer
	if req.Action == "transfer-status" {
		if run.Status == "QUOTED" {
			return errors.New("confirm the quote before checking Hub transfer status")
		}
		if _, err := t.request(ctx, adapter, "Check transfer status through the payer adapter", "GET", path, nil, nil, &transfer); err != nil {
			return err
		}
	} else {
		if run.Status != "QUOTED" {
			return errors.New("this confirmation has already been attempted; check the transfer status")
		}
		if !time.Now().Before(run.ExpiresAt) {
			return errors.New("the quote expired; request a new quote")
		}
		acct, err := t.account(ctx, run.Payer, run.Currency)
		if err != nil {
			return err
		}
		t.result.Accounts = []testAccount{acct}
		if err := testAccountCanPay(acct, run.Amount); err != nil {
			return err
		}
		run.Status = "SUBMITTING"
		if err := d.saveDFSPTestRun(run); err != nil {
			return err
		}
		if _, err := t.request(ctx, adapter, "Accept the quote and submit the sandbox transfer", "PUT", path, map[string]bool{"acceptQuote": true}, nil, &transfer); err != nil {
			return err
		}
	}
	state := transfer.Fulfil.Body.TransferState
	if state == "" {
		state = transfer.Fulfil.TransferState
	}
	if transfer.TransferID != run.ID || state == "" {
		return errors.New("the Hub has not confirmed the final transfer state; check transfer status")
	}
	if run.Status != state {
		run.Status = state
		if err := d.saveDFSPTestRun(run); err != nil {
			return err
		}
	}
	t.result.Message = "Hub transfer state is " + state + "."
	if req.Action == "confirm" && state != "COMMITTED" {
		return fmt.Errorf("expected COMMITTED, received %s", state)
	}
	return nil
}

func testAccountCanPay(acct testAccount, amount string) error {
	desired, err := amountRat(json.Number(amount))
	if err != nil {
		return err
	}
	limit, err := amountRat(acct.DebitCap)
	if err != nil {
		return err
	}
	position, err := amountRat(acct.Position)
	if err != nil {
		return err
	}
	liquidity, err := acct.liquidity()
	if err != nil {
		return err
	}
	if new(big.Rat).Sub(limit, position).Cmp(desired) < 0 || new(big.Rat).Sub(liquidity, position).Cmp(desired) < 0 {
		return errors.New("the payer needs more sandbox liquidity or a higher available debit cap")
	}
	return nil
}
