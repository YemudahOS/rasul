package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var ledgerCurrency = regexp.MustCompile(`^[A-Z]{3}$`)
var ledgerDFSPID = regexp.MustCompile(`^[a-zA-Z0-9]{2,30}$`)

type ledgerParticipant struct {
	Name     string
	IsActive int
	Accounts []ledgerAccount
}

type ledgerAccount struct {
	Currency, LedgerAccountType string
	IsActive                    int
}

func (p ledgerParticipant) account(currency, kind string) *ledgerAccount {
	for _, account := range p.Accounts {
		if account.Currency == currency && account.LedgerAccountType == kind {
			return &account
		}
	}
	return nil
}

func (p ledgerParticipant) accountsActive(currency string) bool {
	position := p.account(currency, "POSITION")
	settlement := p.account(currency, "SETTLEMENT")
	return p.IsActive == 1 && position != nil && position.IsActive == 1 && settlement != nil && settlement.IsActive == 1
}

func (c cluster) ledgerRequest(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	// The Kubernetes service proxy forwards kubectl's timeout query parameter.
	// Central Ledger rejects unknown parameters on routes such as /limits and /positions.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return c.kubectl(ctx, input, append([]string{"--request-timeout=0"}, args...)...)
}

func (c cluster) readLedger(ctx context.Context, path string, target any) error {
	out, err := c.ledgerRequest(ctx, nil, "get", "--raw", c.ledgerPath()+path)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, target)
}

func (c cluster) ensureLedgerRecord(ctx context.Context, path string, payload any, exists func() (bool, error)) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, writeErr := c.ledgerRequest(ctx, body, "create", "--raw", c.ledgerPath()+path, "-f", "-")
	ok, readErr := exists()
	if ok && readErr == nil {
		return nil
	}
	return errors.Join(fmt.Errorf("the Hub did not confirm %s", path), writeErr, readErr)
}

func (c cluster) prepareSandboxLedger(ctx context.Context, id, currency string, progress func(string)) error {
	if !dfspID.MatchString(id) || !isParticipantID(id) || !ledgerCurrency.MatchString(currency) {
		return errors.New("select a simulator with a valid Hub ID and ISO currency")
	}
	return c.prepareDFSPAccounts(ctx, id, currency, true, progress)
}

func (c cluster) prepareDFSPAccounts(ctx context.Context, id, currency string, simulator bool, progress func(string)) error {
	if !ledgerDFSPID.MatchString(id) || !isParticipantID(id) || !ledgerCurrency.MatchString(currency) {
		return errors.New("provide a valid Hub participant ID and ISO currency")
	}
	progress(fmt.Sprintf("Checking the Hub ledger for %s in %s", id, currency))
	var participants []ledgerParticipant
	if err := c.readLedger(ctx, "/participants", &participants); err != nil {
		return fmt.Errorf("read Hub participants: %w", err)
	}
	var participant, hub ledgerParticipant
	for _, record := range participants {
		if strings.EqualFold(record.Name, "Hub") {
			hub = record
		}
		if strings.EqualFold(record.Name, id) {
			if record.Name != id || record.IsActive != 1 {
				return fmt.Errorf("review the existing Hub participant %s before setting up %s", record.Name, id)
			}
			participant = record
		}
	}
	if participant.accountsActive(currency) {
		progress("The participant already has active ledger accounts")
		return nil
	}
	if hub.Name == "" || hub.IsActive != 1 {
		return errors.New("the built-in Hub ledger participant is missing or inactive")
	}
	path := "/participants/" + id
	position := participant.account(currency, "POSITION")
	settlement := participant.account(currency, "SETTLEMENT")
	if (position == nil) != (settlement == nil) || (position != nil && (position.IsActive != 0 || settlement.IsActive != 0)) {
		return fmt.Errorf("review the partially configured %s accounts for %s in the Hub ledger", currency, id)
	}
	if position == nil && slices.ContainsFunc(participant.Accounts, func(a ledgerAccount) bool { return a.Currency == currency }) {
		return fmt.Errorf("review the existing %s accounts for %s before creating its position and settlement accounts", currency, id)
	}
	if err := c.ensureDFSPSettlementModel(ctx, currency, simulator, progress); err != nil {
		return err
	}
	if simulator {
		if err := c.ensureSandboxHubAccounts(ctx, hub, currency, progress); err != nil {
			return err
		}
	} else {
		for _, kind := range []string{"HUB_RECONCILIATION", "HUB_MULTILATERAL_SETTLEMENT"} {
			if account := hub.account(currency, kind); account == nil || account.IsActive != 1 {
				return fmt.Errorf("configure the Hub's %s account for %s before onboarding this DFSP", kind, currency)
			}
		}
	}
	if position == nil {
		progress(fmt.Sprintf("Registering %s and creating its %s ledger accounts", id, currency))
		if err := c.ensureLedgerRecord(ctx, "/participants", map[string]string{"name": id, "currency": currency}, func() (bool, error) {
			err := c.readLedger(ctx, path, &participant)
			return participant.Name == id && participant.IsActive == 1 && participant.account(currency, "POSITION") != nil && participant.account(currency, "SETTLEMENT") != nil, err
		}); err != nil {
			return err
		}
	}
	if participant.accountsActive(currency) {
		return nil
	}
	return c.activateDFSPAccounts(ctx, path, currency, progress)
}

func (c cluster) ensureSandboxHubAccounts(ctx context.Context, hub ledgerParticipant, currency string, progress func(string)) error {
	path := "/participants/" + hub.Name
	for _, kind := range []string{"HUB_RECONCILIATION", "HUB_MULTILATERAL_SETTLEMENT"} {
		if account := hub.account(currency, kind); account != nil {
			if account.IsActive != 1 {
				return fmt.Errorf("the Hub %s account for %s is inactive", kind, currency)
			}
			continue
		}
		progress(fmt.Sprintf("Creating the Hub %s account for %s", kind, currency))
		if err := c.ensureLedgerRecord(ctx, path+"/accounts", map[string]string{"currency": currency, "type": kind}, func() (bool, error) {
			err := c.readLedger(ctx, path, &hub)
			account := hub.account(currency, kind)
			return account != nil && account.IsActive == 1, err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c cluster) ensureDFSPSettlementModel(ctx context.Context, currency string, simulator bool, progress func(string)) error {
	const path = "/settlementModels"
	type model struct {
		Currency            string
		LedgerAccountTypeID string `json:"ledgerAccountTypeId"`
		IsActive            bool
	}
	available := func() (bool, error) {
		var models []model
		if err := c.readLedger(ctx, path, &models); err != nil {
			return false, err
		}
		var matches, defaults []model
		for _, model := range models {
			switch model.Currency {
			case currency:
				matches = append(matches, model)
			case "":
				defaults = append(defaults, model)
			}
		}
		if len(matches) == 0 {
			matches = defaults
		}
		if len(matches) == 0 {
			return false, nil
		}
		if !simulator {
			return slices.ContainsFunc(matches, func(m model) bool { return m.IsActive && m.LedgerAccountTypeID == "POSITION" }), nil
		}
		if len(matches) != 1 || !matches[0].IsActive || matches[0].LedgerAccountTypeID != "POSITION" {
			return false, fmt.Errorf("review the existing settlement models for %s before setting up its simulator", currency)
		}
		return true, nil
	}
	if ok, err := available(); ok || err != nil {
		return err
	}
	if !simulator {
		return fmt.Errorf("configure an active settlement model for %s before onboarding this DFSP", currency)
	}
	progress("Creating a deferred net settlement model for " + currency)
	return c.ensureLedgerRecord(ctx, path, map[string]any{
		"name": "SANDBOX" + currency + "DeferredNet", "currency": currency,
		"settlementGranularity": "NET", "settlementInterchange": "MULTILATERAL", "settlementDelay": "DEFERRED",
		"ledgerAccountType": "POSITION", "settlementAccountType": "SETTLEMENT",
		"requireLiquidityCheck": true, "autoPositionReset": true,
	}, available)
}

func (c cluster) activateDFSPAccounts(ctx context.Context, path, currency string, progress func(string)) error {
	for _, resource := range []string{"limits", "positions"} {
		var records []struct{ Currency string }
		if err := c.readLedger(ctx, path+"/"+resource, &records); err != nil {
			return fmt.Errorf("check existing participant %s before activation: %w", resource, err)
		}
		if slices.ContainsFunc(records, func(record struct{ Currency string }) bool { return record.Currency == currency }) {
			return fmt.Errorf("review the existing %s for %s before activating these accounts", resource, currency)
		}
	}
	// Central Ledger v17 uses its configured initial position when the submitted value is zero.
	const checkDefault = `const v=require('./src/lib/config').PARTICIPANT_INITIAL_POSITION; process.exit(v === 0 || v === '0' ? 0 : 1)`
	if _, err := c.kubectl(ctx, nil, "--namespace", c.namespace, "exec", "deployment/"+c.switchRelease+"-centralledger-service", "--container", "centralledger-service", "--", "node", "-e", checkDefault); err != nil {
		return fmt.Errorf("could not verify a zero default initial position in Central Ledger: %w", err)
	}
	progress("Activating the participant accounts with zero opening position and zero debit cap")
	return c.ensureLedgerRecord(ctx, path+"/initialPositionAndLimits", map[string]any{
		"currency": currency, "initialPosition": 0,
		"limit": map[string]any{"type": "NET_DEBIT_CAP", "value": 0},
	}, func() (bool, error) {
		var participant ledgerParticipant
		err := c.readLedger(ctx, path, &participant)
		return participant.accountsActive(currency), err
	})
}
