package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"
)

func (a *API) mojaloopView(w http.ResponseWriter, request *http.Request) {
	if !a.authorized(request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	profilePath := os.Getenv("RASUL_MOJALOOP_PROFILE")
	if profilePath == "" {
		http.Error(w, "Set RASUL_MOJALOOP_PROFILE on the control server to enable the sandbox dashboard.", http.StatusServiceUnavailable)
		return
	}
	timeout := 30 * time.Second
	view := request.PathValue("view")
	if view == "images" {
		timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()
	var output bytes.Buffer
	runner, err := loadSandboxRunner(ctx, profilePath, os.Getenv("RASUL_MOJALOOP_CHART_DIR"), &output)
	if err != nil {
		http.Error(w, "The configured Mojaloop profile could not be loaded.", http.StatusServiceUnavailable)
		return
	}
	if view == "status" && request.URL.Query().Get("deployment") == "latest" {
		a.mojaloopDeploy.mu.Lock()
		run := a.mojaloopDeploy.run
		a.mojaloopDeploy.mu.Unlock()
		if run.Context == runner.profile.Context && run.Namespace != "" {
			runner.profile.Namespace = run.Namespace
		}
	}
	result := struct {
		Context      string          `json:"context"`
		Namespace    string          `json:"namespace"`
		Version      string          `json:"chartVersion"`
		Plans        []sandboxPlan   `json:"plans,omitempty"`
		Changes      []sandboxChange `json:"changes,omitempty"`
		Observations string          `json:"observations,omitempty"`
		Error        string          `json:"error,omitempty"`
	}{Context: runner.profile.Context, Namespace: runner.profile.Namespace, Version: mojaloopVersion}
	switch view {
	case "plan":
		result.Plans, err = runner.plan("")
	case "check":
		err = runner.checkProfile()
	case "diff":
		result.Changes, err = runner.diff()
	case "images":
		var plans []sandboxPlan
		plans, err = runner.plan("")
		if err == nil {
			err = runner.verifyImages(plans)
		}
	case "status":
		err = runner.status()
	default:
		http.NotFound(w, request)
		return
	}
	if err != nil {
		result.Error = err.Error()
	}
	result.Observations = output.String()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
