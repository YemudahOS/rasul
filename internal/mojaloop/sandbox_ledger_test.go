package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPrepareSandboxLedgerResumesPartialRegistration(t *testing.T) {
	ctx := context.Background()
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	hub := ledgerParticipant{Name: "Hub", IsActive: 1}
	participant := ledgerParticipant{Name: "mtn", IsActive: 1}
	models := []map[string]any{}
	var writes []string
	target.run = func(ctx context.Context, input []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" {
			t.Fatalf("unexpected program %s", program)
		}
		if slices.Contains(args, "exec") {
			return nil, nil
		}
		var requestTimeout string
		for _, arg := range args {
			if timeout, ok := strings.CutPrefix(arg, "--request-timeout="); ok {
				requestTimeout = timeout
			}
		}
		if _, bounded := ctx.Deadline(); !bounded || requestTimeout != "0" {
			t.Fatal("Central Ledger requests must be bounded without a timeout query parameter")
		}
		raw := slices.Index(args, "--raw")
		path := strings.TrimPrefix(args[raw+1], target.ledgerPath())
		if len(input) == 0 {
			switch path {
			case "/participants":
				return json.Marshal([]ledgerParticipant{hub, participant})
			case "/participants/Hub":
				return json.Marshal(hub)
			case "/participants/mtn":
				return json.Marshal(participant)
			case "/settlementModels":
				return json.Marshal(models)
			case "/participants/mtn/limits", "/participants/mtn/positions":
				return []byte(`[]`), nil
			default:
				t.Fatalf("unexpected read %s", path)
			}
		}
		writes = append(writes, path)
		var body map[string]any
		if err := json.Unmarshal(input, &body); err != nil || body["currency"] != "LRD" {
			t.Fatalf("invalid %s request %s", path, input)
		}
		switch path {
		case "/settlementModels":
			if body["settlementDelay"] != "DEFERRED" || body["settlementGranularity"] != "NET" || body["requireLiquidityCheck"] != true {
				t.Fatalf("unexpected settlement model %s", input)
			}
			models = append(models, map[string]any{"currency": "LRD", "isActive": true, "ledgerAccountTypeId": "POSITION"})
			return nil, errors.New("response lost after model creation")
		case "/participants/Hub/accounts":
			hub.Accounts = append(hub.Accounts, ledgerAccount{"LRD", body["type"].(string), 1})
		case "/participants":
			if body["name"] != participant.Name || len(hub.Accounts) != 2 || len(models) != 1 {
				t.Fatal("participant provisioning did not use the existing ID and required Hub resources")
			}
			participant.Accounts = []ledgerAccount{{"LRD", "POSITION", 0}, {"LRD", "SETTLEMENT", 0}}
		case "/participants/mtn/initialPositionAndLimits":
			limit := body["limit"].(map[string]any)
			if body["initialPosition"] != float64(0) || limit["type"] != "NET_DEBIT_CAP" || limit["value"] != float64(0) {
				t.Fatalf("unexpected opening position or debit cap %s", input)
			}
			for i := range participant.Accounts {
				participant.Accounts[i].IsActive = 1
			}
		default:
			t.Fatalf("unexpected write %s", path)
		}
		return nil, nil
	}
	for i := 0; i < 2; i++ {
		if err := target.prepareSandboxLedger(ctx, "mtn", "LRD", func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"/settlementModels", "/participants/Hub/accounts", "/participants/Hub/accounts", "/participants", "/participants/mtn/initialPositionAndLimits"}
	if !slices.Equal(writes, want) || !participant.accountsActive("LRD") {
		t.Fatalf("unexpected ledger state after retry: writes %v, participant %+v", writes, participant)
	}
}

func TestRealDFSPRegistrationRequiresExistingSettlementSetup(t *testing.T) {
	for _, hasModel := range []bool{false, true} {
		target := cluster{namespace: "mojaloop", switchRelease: "switch"}
		hub := ledgerParticipant{Name: "Hub", IsActive: 1, Accounts: []ledgerAccount{
			{"LRD", "HUB_RECONCILIATION", 1}, {"LRD", "HUB_MULTILATERAL_SETTLEMENT", 1},
		}}
		participant := ledgerParticipant{}
		var writes []string
		target.run = func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
			if slices.Contains(args, "exec") {
				return nil, nil
			}
			path := strings.TrimPrefix(args[slices.Index(args, "--raw")+1], target.ledgerPath())
			if len(input) == 0 {
				switch path {
				case "/participants":
					return json.Marshal([]ledgerParticipant{hub, participant})
				case "/participants/Winaggregator":
					return json.Marshal(participant)
				case "/participants/Winaggregator/limits", "/participants/Winaggregator/positions":
					return []byte("[]"), nil
				case "/settlementModels":
					if hasModel {
						return []byte(`[{"currency":"LRD","isActive":true,"ledgerAccountTypeId":"POSITION"}]`), nil
					}
					return []byte("[]"), nil
				}
			}
			writes = append(writes, path)
			switch path {
			case "/participants":
				if string(input) != `{"currency":"LRD","name":"Winaggregator"}` {
					t.Fatalf("participant ID or currency changed: %s", input)
				}
				participant = ledgerParticipant{Name: "Winaggregator", IsActive: 1, Accounts: []ledgerAccount{
					{"LRD", "POSITION", 0}, {"LRD", "SETTLEMENT", 0},
				}}
			case "/participants/Winaggregator/initialPositionAndLimits":
				if string(input) != `{"currency":"LRD","initialPosition":0,"limit":{"type":"NET_DEBIT_CAP","value":0}}` {
					t.Fatalf("unexpected initial financial state: %s", input)
				}
				for i := range participant.Accounts {
					participant.Accounts[i].IsActive = 1
				}
			default:
				t.Fatalf("unexpected ledger request %s: %s", path, input)
			}
			return nil, nil
		}
		for i := 0; i < 2; i++ {
			err := target.prepareDFSPAccounts(context.Background(), "Winaggregator", "LRD", false, func(string) {})
			if (err == nil) != hasModel {
				t.Fatalf("settlement model present %t, got error %v", hasModel, err)
			}
		}
		if !hasModel && len(writes) != 0 {
			t.Fatalf("registration without a settlement model wrote %v", writes)
		}
		if hasModel && !slices.Equal(writes, []string{"/participants", "/participants/Winaggregator/initialPositionAndLimits"}) {
			t.Fatalf("unexpected writes including retry: %v", writes)
		}
	}
}
