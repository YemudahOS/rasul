package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const realDFSPLabel = "rasul.mojaloop.io/real-dfsp"

func realDFSPRecordName(id string) string {
	return "rasul-real-dfsp-" + strings.ToLower(id)
}

func (c cluster) realDFSPRecords(ctx context.Context) (map[string]string, error) {
	raw, err := c.kubectl(ctx, nil, "-n", c.namespace, "get", "configmaps", "-l", realDFSPLabel, "-o", "json")
	if err != nil {
		return nil, err
	}
	var records struct {
		Items []struct {
			Metadata struct{ Labels, Annotations map[string]string }
		}
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	result := make(map[string]string, len(records.Items))
	for _, record := range records.Items {
		result[record.Metadata.Labels[realDFSPLabel]] = record.Metadata.Annotations[realAdapterConnection]
	}
	return result, nil
}

func (c cluster) recordRealDFSP(ctx context.Context, id string) error {
	record, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name": realDFSPRecordName(id), "labels": map[string]string{realDFSPLabel: id},
		},
	})
	if err != nil {
		return err
	}
	_, err = c.kubectl(ctx, record, "-n", c.namespace, "apply", "-f", "-", "-o", "name")
	return err
}

func (d *dashboard) onboardRealDFSP(ctx context.Context, mcm mcmCertificateClient, path string, req dfspCertificateRequest, ca mcmCA, enrollment mcmEnrollment, progress func(string)) error {
	if !ledgerDFSPID.MatchString(req.DFSP) || !isParticipantID(req.DFSP) {
		return errors.New("the real DFSP's Hub ID must contain 2–30 letters or digits")
	}
	if d.sandboxEnrollmentID(req.DFSP, ca, enrollment) != "" {
		return errors.New("this enrollment uses a Rasul simulator certificate; use Set up simulator")
	}
	var participants []mcmParticipant
	if err := mcm.call(ctx, "GET", "/dfsps", nil, &participants); err != nil {
		return err
	}
	var currency string
	for _, participant := range participants {
		if participant.ID == req.DFSP {
			currency = participant.MonetaryZoneID
		} else if strings.EqualFold(participant.ID, req.DFSP) {
			return errors.New("multiple Connection Manager records match this Hub participant ID")
		}
	}
	if !ledgerCurrency.MatchString(currency) || req.Currency != currency {
		return errors.New("refresh DFSPs and check the participant's currency in Connection Manager")
	}
	target := d.configuredCluster()
	if dfspID.MatchString(req.DFSP) {
		label, err := target.kubectl(ctx, nil, "get", "namespace", "dfsp-"+req.DFSP, "--ignore-not-found",
			"-o", `jsonpath={.metadata.labels.rasul\.mojaloop\.io/dfsp}`)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(label)) == req.DFSP {
			return errors.New("this participant already has a Rasul simulator namespace; review its deployment before onboarding a real DFSP")
		}
	}
	progress("Publishing the DFSP certificate bundle and IP whitelist through Connection Manager")
	if err := mcm.call(ctx, "POST", path+"/onboard", nil, nil); err != nil {
		return err
	}
	if err := target.prepareDFSPAccounts(ctx, req.DFSP, currency, false, progress); err != nil {
		return fmt.Errorf("Connection Manager published the bundle, but Hub ledger registration is incomplete: %w", err)
	}
	if err := target.recordRealDFSP(ctx, req.DFSP); err != nil {
		return fmt.Errorf("the Hub ledger is ready, but Rasul could not save the adapter type: %w", err)
	}
	progress("The real DFSP is registered in the Hub ledger. Connect its real adapter to configure callbacks.")
	return nil
}
