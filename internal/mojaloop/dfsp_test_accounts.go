package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type testAccount struct {
	DFSP         string      `json:"dfsp"`
	Currency     string      `json:"currency"`
	Settlement   json.Number `json:"settlement"`
	Position     json.Number `json:"position"`
	DebitCap     json.Number `json:"debitCap"`
	SettlementID int         `json:"-"`
}

func (t dfspTestClient) account(ctx context.Context, dfsp, currency string) (testAccount, error) {
	acct := testAccount{DFSP: dfsp, Currency: currency}
	path := "/participants/" + dfsp
	var accounts []struct {
		ID, IsActive                int
		LedgerAccountType, Currency string
		Value                       json.Number
	}
	if err := t.ledger(ctx, "Read "+dfsp+" ledger accounts", "GET", path+"/accounts", nil, &accounts); err != nil {
		return acct, err
	}
	for _, row := range accounts {
		if row.Currency != currency || row.IsActive != 1 {
			continue
		}
		switch row.LedgerAccountType {
		case "POSITION":
			acct.Position = row.Value
		case "SETTLEMENT":
			acct.SettlementID, acct.Settlement = row.ID, row.Value
		}
	}
	if acct.SettlementID == 0 || acct.Settlement == "" || acct.Position == "" {
		return acct, fmt.Errorf("%s needs active position and settlement accounts in %s", dfsp, currency)
	}
	var limits []struct {
		Currency string
		Limit    struct {
			Type  string
			Value json.Number
		}
	}
	if err := t.ledger(ctx, "Read "+dfsp+" debit cap", "GET", path+"/limits", nil, &limits); err != nil {
		return acct, err
	}
	for _, row := range limits {
		if row.Currency == currency && row.Limit.Type == "NET_DEBIT_CAP" {
			acct.DebitCap = row.Limit.Value
			return acct, nil
		}
	}
	return acct, fmt.Errorf("%s needs a net debit cap in %s", dfsp, currency)
}

func (t dfspTestClient) check(ctx context.Context, req dfspTestRequest) error {
	for _, id := range []string{req.Payer, req.Payee} {
		if _, err := t.request(ctx, testSimulator(id, "scheme-adapter"), "Check "+id+" adapter", "GET", "/", nil, nil, nil); err != nil {
			return err
		}
		acct, err := t.account(ctx, id, req.Currency)
		if err != nil {
			return err
		}
		t.result.Accounts = append(t.result.Accounts, acct)
		if err := t.checkCallbacks(ctx, id); err != nil {
			return err
		}
	}
	if _, err := t.testOracles(ctx); err != nil {
		return err
	}
	t.result.Message = "Both adapters and Hub callbacks are ready. Review the payer’s debit cap and settlement balance before submitting a transfer."
	return nil
}

func (t dfspTestClient) checkCallbacks(ctx context.Context, id string) error {
	var records []endpoint
	if err := t.ledger(ctx, "Check "+id+" callbacks", "GET", "/participants/"+id+"/endpoints", nil, &records); err != nil {
		return err
	}
	byType := map[string]string{}
	for _, record := range records {
		byType[record.Type] = record.Value
	}
	for _, want := range sandboxCallbacks {
		if byType[want.Type] != "http://"+simulatorHost(id)+":4000"+want.Value {
			return fmt.Errorf("%s is missing its configured Hub callback %s", id, want.Type)
		}
	}
	return nil
}

func amountRat(value json.Number) (*big.Rat, error) {
	n, ok := new(big.Rat).SetString(value.String())
	if !ok {
		return nil, errors.New("the ledger returned an invalid amount")
	}
	return n, nil
}

func (a testAccount) liquidity() (*big.Rat, error) {
	value, err := amountRat(a.Settlement)
	if err != nil {
		return nil, err
	}
	// Central Ledger represents a credit balance in the settlement account as a negative position.
	return value.Neg(value), nil
}

func ledgerDecimal(v *big.Rat) string {
	return strings.TrimRight(strings.TrimRight(v.FloatString(4), "0"), ".")
}

type testFundRecord struct {
	ID, Target string
}

func (d *dashboard) testStateDir() (string, error) {
	if d.environmentFile == "" {
		return "", errors.New("AMDTK test storage is unavailable")
	}
	return d.environmentFile + ".dfsp-tests", nil
}

func (d *dashboard) fundDFSPTest(ctx context.Context, req dfspTestRequest, t dfspTestClient) error {
	acct, err := t.account(ctx, req.Payer, req.Currency)
	if err != nil {
		return err
	}
	t.result.Accounts = []testAccount{acct}
	target, _ := amountRat(json.Number(req.Amount))
	limit, err := amountRat(acct.DebitCap)
	if err != nil {
		return err
	}
	liquidity, err := acct.liquidity()
	if err != nil {
		return err
	}
	base := "/participants/" + req.Payer
	if limit.Cmp(target) < 0 {
		payload := map[string]any{"currency": req.Currency, "limit": map[string]any{
			"type": "NET_DEBIT_CAP", "value": json.Number(req.Amount), "alarmPercentage": 10,
		}}
		if err := t.ledger(ctx, "Raise sandbox net debit cap", "PUT", base+"/limits", payload, nil); err != nil {
			return err
		}
	}
	dir, err := d.testStateDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "fund-"+req.Payer+"-"+req.Currency+".json")
	var pending testFundRecord
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, &pending); err != nil || !testingUUID.MatchString(pending.ID) || !validTestAmount(pending.Target) {
			return errors.New("the pending sandbox funding record needs review")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if pending.ID != "" {
		prior, _ := amountRat(json.Number(pending.Target))
		if liquidity.Cmp(prior) < 0 {
			return fmt.Errorf("sandbox funding %s is pending; check its Hub status before requesting more", pending.ID)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if liquidity.Cmp(target) < 0 {
		id, err := testID()
		if err != nil {
			return err
		}
		if err := writeSettings(path, testFundRecord{ID: id, Target: req.Amount}); err != nil {
			return err
		}
		payload := map[string]any{
			"transferId": id, "externalReference": id, "action": "recordFundsIn", "reason": "AMDTK sandbox test liquidity",
			"amount": map[string]string{"currency": req.Currency, "amount": ledgerDecimal(new(big.Rat).Sub(target, liquidity))},
		}
		if err := t.ledger(ctx, "Record sandbox funds in", "POST", fmt.Sprintf("%s/accounts/%d", base, acct.SettlementID), payload, nil); err != nil {
			return fmt.Errorf("check sandbox funding %s before retrying: %w", id, err)
		}
		for attempt := 0; attempt < 5; attempt++ {
			acct, err = t.account(ctx, req.Payer, req.Currency)
			if err != nil {
				return err
			}
			liquidity, err = acct.liquidity()
			if err != nil {
				return err
			}
			if liquidity.Cmp(target) >= 0 {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if liquidity.Cmp(target) < 0 {
			return fmt.Errorf("sandbox funding %s was accepted and is still pending", id)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	acct, err = t.account(ctx, req.Payer, req.Currency)
	if err != nil {
		return err
	}
	t.result.Accounts = []testAccount{acct}
	t.result.Message = "The payer has the requested sandbox liquidity and debit cap."
	return nil
}
