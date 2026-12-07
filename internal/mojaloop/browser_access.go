package mojaloop

import (
	"context"
	"net/http"
	"strings"
	"time"
)

func (d *dashboard) browserAccess(w http.ResponseWriter, r *http.Request) {
	settings := d.environment()
	writeJSON(w, http.StatusOK, struct {
		Proxied    bool   `json:"proxied"`
		ToolkitURL string `json:"toolkitURL,omitempty"`
		MCMURL     string `json:"mcmURL,omitempty"`
	}{
		Proxied:    strings.HasPrefix(d.requestOrigin(r), "https://"),
		ToolkitURL: settings.ToolkitURL,
		MCMURL:     settings.MCMURL,
	})
}

func (d *dashboard) browserServices(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	type status struct {
		Toolkit         string `json:"toolkit"`
		MCM             string `json:"mcm"`
		MCMInstall      bool   `json:"mcmInstall"`
		MCMInstallError string `json:"mcmInstallError,omitempty"`
		MCMRepair       bool   `json:"mcmRepair"`
	}
	result := status{Toolkit: "unknown", MCM: "unknown"}
	if _, err := d.mcmValuesPath(); err != nil {
		result.MCMInstallError = err.Error()
	} else {
		result.MCMInstall = true
	}
	frontend := d.cluster.switchRelease + "-ml-testing-toolkit-frontend"
	backend := d.cluster.switchRelease + "-ml-testing-toolkit-backend"
	if services, err := d.cluster.serviceNames(ctx, d.cluster.namespace, frontend, backend); err == nil {
		result.Toolkit = "missing"
		if services[frontend] && services[backend] {
			result.Toolkit = "installed"
		}
	}
	if services, err := d.cluster.serviceNames(ctx, mcmNamespace, mcmLegacySvc, mcmFullName+"-api", mcmFullName+"-ui"); err == nil {
		result.MCM = "missing"
		if services[mcmLegacySvc] {
			result.MCM = "legacy"
		} else if services[mcmFullName+"-api"] && services[mcmFullName+"-ui"] {
			result.MCM = "installed"
		} else if len(services) != 0 {
			result.MCM = "incomplete"
		}
		if result.MCM != "legacy" {
			if releases, err := d.cluster.releases(ctx, mcmNamespace); err == nil {
				for _, item := range releases {
					if item.Name != mcmRelease || !item.isChart(mcmChart) {
						continue
					}
					switch {
					case item.Status == "failed":
						result.MCM = "failed"
						result.MCMRepair = item.Chart == mcmChart+"-"+mcmVersion
					case mcmPending(item.Status):
						result.MCM = item.Status
						if latest, err := d.cluster.latestMCMRevision(ctx); err == nil {
							result.MCMRepair = latest.Status == item.Status && latest.retryable(time.Now(), d.cluster.timeout)
						}
					}
					break
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (c cluster) serviceNames(ctx context.Context, namespace string, names ...string) (map[string]bool, error) {
	args := []string{"--namespace", namespace, "get", "service", "--ignore-not-found", "-o", "name"}
	out, err := c.kubectl(ctx, nil, append(args, names...)...)
	if err != nil {
		return nil, err
	}
	services := make(map[string]bool)
	for _, line := range strings.Fields(string(out)) {
		if name, ok := strings.CutPrefix(line, "service/"); ok {
			services[name] = true
		}
	}
	return services, nil
}

func (d *dashboard) hubParticipants(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	participants, err := d.cluster.participants(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not load participants from the Hub ledger."})
		return
	}
	writeJSON(w, http.StatusOK, participants)
}
