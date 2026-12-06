package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

func (d *dashboard) removeAdapter(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DFSP string `json:"dfsp"`
	}
	if !decodeRequest(w, r, &req) || !dfspID.MatchString(req.DFSP) || !isParticipantID(req.DFSP) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a valid DFSP ID"})
		return
	}
	d.startOperation(w, "remove-adapter", req.DFSP, "Checking adapter ownership", func(ctx context.Context, progress func(string)) error {
		return d.cluster.uninstallAdapter(ctx, req.DFSP, progress)
	})
}

func (c cluster) uninstallAdapter(ctx context.Context, dfsp string, progress func(string)) error {
	namespace := "dfsp-" + dfsp
	if namespace == c.namespace {
		return errors.New("the DFSP namespace conflicts with the Hub namespace")
	}
	managed, err := c.managedNamespace(ctx, dfsp, namespace)
	if err != nil {
		return err
	}
	if !managed {
		progress("Adapter already absent for " + dfsp)
		return nil
	}
	releases, err := c.releases(ctx, namespace)
	if err != nil {
		return err
	}
	for _, candidate := range releases {
		if candidate.Name != dfspRelease {
			continue
		}
		if !candidate.isChart(simulatorChart) {
			return fmt.Errorf("release %s in %s belongs to %s", dfspRelease, namespace, candidate.Chart)
		}
		switch candidate.Status {
		case "deployed", "failed", "uninstalling":
		default:
			return fmt.Errorf("release %s is %s; inspect Helm before retrying", dfspRelease, candidate.Status)
		}
		values, err := c.helm(ctx, "get", "values", dfspRelease, "--namespace", namespace, "--output", "json")
		if err != nil {
			return err
		}
		var config struct {
			Simulators map[string]json.RawMessage
		}
		if err := json.Unmarshal(values, &config); err != nil {
			return fmt.Errorf("read DFSP release values: %w", err)
		}
		if _, ok := config.Simulators[dfsp]; !ok || len(config.Simulators) != 1 {
			return fmt.Errorf("release %s in %s is not dedicated to %s", dfspRelease, namespace, dfsp)
		}
		progress("Removing the adapter, simulator and Redis for " + dfsp)
		_, err = c.helm(ctx, "uninstall", dfspRelease, "--namespace", namespace,
			"--wait", "--cascade", "foreground", "--ignore-not-found", "--timeout", c.timeout.String())
		if err != nil {
			return err
		}
		progress("Adapter, simulator and Redis removed for " + dfsp)
		return nil
	}
	progress("Adapter already absent for " + dfsp)
	return nil
}
