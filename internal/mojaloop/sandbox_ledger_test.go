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
	target.run = func(_ context.Context, input []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" {
			t.Fatalf("unexpected program %s", program)
		}
		if slices.Contains(args, "exec") {
			return nil, nil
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
