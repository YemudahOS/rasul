package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type endpoint struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

var sandboxCallbacks = []endpoint{
	{"FSPIOP_CALLBACK_URL_AUTHORIZATIONS", ""},
	{"FSPIOP_CALLBACK_URL_PARTICIPANT_PUT", "/participants/{{partyIdType}}/{{partyIdentifier}}"},
	{"FSPIOP_CALLBACK_URL_PARTICIPANT_PUT_ERROR", "/participants/{{partyIdType}}/{{partyIdentifier}}/error"},
	{"FSPIOP_CALLBACK_URL_PARTICIPANT_BATCH_PUT", "/participants/{{requestId}}"},
	{"FSPIOP_CALLBACK_URL_PARTICIPANT_BATCH_PUT_ERROR", "/participants/{{requestId}}/error"},
	{"FSPIOP_CALLBACK_URL_PARTIES_GET", "/parties/{{partyIdType}}/{{partyIdentifier}}"},
	{"FSPIOP_CALLBACK_URL_PARTIES_PUT", "/parties/{{partyIdType}}/{{partyIdentifier}}"},
	{"FSPIOP_CALLBACK_URL_PARTIES_PUT_ERROR", "/parties/{{partyIdType}}/{{partyIdentifier}}/error"},
	{"FSPIOP_CALLBACK_URL_QUOTES", ""},
	{"FSPIOP_CALLBACK_URL_TRX_REQ_SERVICE", ""},
	{"FSPIOP_CALLBACK_URL_TRANSFER_POST", "/transfers"},
	{"FSPIOP_CALLBACK_URL_TRANSFER_PUT", "/transfers/{{transferId}}"},
	{"FSPIOP_CALLBACK_URL_TRANSFER_ERROR", "/transfers/{{transferId}}/error"},
}

func (c cluster) participantsPath() string {
	return c.ledgerPath() + "/participants"
}

func (c cluster) ledgerPath() string {
	return "/api/v1/namespaces/" + c.namespace + "/services/http:" + c.switchRelease +
		"-centralledger-service:80/proxy"
}

func (c cluster) planCallbacks(ctx context.Context, dfsp, namespace string) ([]endpoint, error) {
	return c.planCallbackBase(ctx, dfsp, "http://dfsp-sim-"+dfsp+"-scheme-adapter."+namespace+".svc.cluster.local:4000")
}

func (c cluster) planCallbackBase(ctx context.Context, dfsp, base string) ([]endpoint, error) {
	path := c.participantsPath() + "/" + dfsp
	out, err := c.kubectl(ctx, nil, "get", "--raw", path)
	if err != nil {
		return nil, fmt.Errorf("verify %s is onboarded in the Hub before connecting callbacks: %w", dfsp, err)
	}
	var participant ledgerParticipant
	if err := json.Unmarshal(out, &participant); err != nil {
		return nil, fmt.Errorf("read Hub participant: %w", err)
	}
	hasActiveAccount := false
	for _, account := range participant.Accounts {
		hasActiveAccount = hasActiveAccount || account.IsActive == 1
	}
	if participant.Name != dfsp || participant.IsActive != 1 || !hasActiveAccount {
		return nil, fmt.Errorf("onboard %s and activate its ledger accounts before connecting callbacks", dfsp)
	}
	out, err = c.kubectl(ctx, nil, "get", "--raw", path+"/endpoints")
	if err != nil {
		return nil, err
	}
	var existing []endpoint
	if err := json.Unmarshal(out, &existing); err != nil {
		return nil, fmt.Errorf("read current callbacks: %w", err)
	}
	current := make(map[string]string, len(existing))
	for _, entry := range existing {
		current[entry.Type] = entry.Value
	}
	var missing []endpoint
	for _, callback := range sandboxCallbacks {
		value := base + callback.Value
		if previous, exists := current[callback.Type]; exists {
			if previous != value {
				return nil, fmt.Errorf("%s already has a different %s callback; review that endpoint in the Hub ledger", dfsp, callback.Type)
			}
			continue
		}
		missing = append(missing, endpoint{callback.Type, value})
	}
	return missing, nil
}

func (c cluster) connectCallbacks(ctx context.Context, dfsp, namespace string) error {
	return c.connectCallbackBase(ctx, dfsp, "http://dfsp-sim-"+dfsp+"-scheme-adapter."+namespace+".svc.cluster.local:4000")
}

func (c cluster) connectCallbackBase(ctx context.Context, dfsp, base string) error {
	missing, err := c.planCallbackBase(ctx, dfsp, base)
	if err != nil {
		return err
	}
	for _, callback := range missing {
		body, err := json.Marshal(callback)
		if err != nil {
			return err
		}
		if _, err := c.ledgerRequest(ctx, body, "create", "--raw", c.participantsPath()+"/"+dfsp+"/endpoints", "-f", "-"); err != nil {
			return fmt.Errorf("register %s: %w", callback.Type, err)
		}
	}
	if remaining, err := c.planCallbackBase(ctx, dfsp, base); err != nil {
		return err
	} else if len(remaining) != 0 {
		return errors.New("the Hub did not confirm all callback URLs")
	}
	return nil
}
