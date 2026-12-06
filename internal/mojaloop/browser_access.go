package mojaloop

import (
	"context"
	"net/http"
	"strings"
	"time"
)

func (d *dashboard) browserAccess(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Proxied    bool   `json:"proxied"`
		ToolkitURL string `json:"toolkitURL,omitempty"`
	}{
		Proxied:    strings.HasPrefix(d.requestOrigin(r), "https://"),
		ToolkitURL: d.toolkitURL,
	})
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
