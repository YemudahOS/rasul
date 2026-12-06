package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

type sandboxDeployment struct {
	context context.Context
	mu      sync.Mutex
	run     sandboxDeploymentRun
}

type sandboxDeploymentRun struct {
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
	Stage     string `json:"stage"`
	Error     string `json:"error,omitempty"`
}

func (a *API) mojaloopDeployment(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	deployment := &a.mojaloopDeploy
	result := struct {
		Enabled       bool                 `json:"enabled"`
		Context       string               `json:"context,omitempty"`
		DeploymentURL string               `json:"deploymentUrl,omitempty"`
		Run           sandboxDeploymentRun `json:"run"`
	}{}
	if deployment.context != nil {
		runner, err := loadSandboxRunner(r.Context(), os.Getenv("RASUL_MOJALOOP_PROFILE"), os.Getenv("RASUL_MOJALOOP_CHART_DIR"), io.Discard)
		if err != nil {
			http.Error(w, "Configure a valid Mojaloop profile on the deployment server.", http.StatusServiceUnavailable)
			return
		}
		result.Enabled = true
		result.Context = runner.profile.Context
	} else if target, err := url.Parse(os.Getenv("RASUL_MOJALOOP_DEPLOY_URL")); err == nil &&
		target.Hostname() != "" && target.User == nil && (target.Scheme == "http" || target.Scheme == "https") {
		target.Fragment = "mojaloop"
		result.DeploymentURL = target.String()
	}
	deployment.mu.Lock()
	result.Run = deployment.run
	deployment.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (a *API) startMojaloopDeployment(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	deployment := &a.mojaloopDeploy
	if deployment.context == nil {
		http.Error(w, "Dashboard deployment is disabled on this control server.", http.StatusForbidden)
		return
	}
	var body struct{ Context, Namespace string }
	if err := decode(w, r, &body); err != nil || !sandboxName.MatchString(body.Namespace) {
		http.Error(w, "Choose a valid Kubernetes namespace.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(deployment.context, time.Hour)
	runner, err := loadSandboxRunner(ctx, os.Getenv("RASUL_MOJALOOP_PROFILE"), os.Getenv("RASUL_MOJALOOP_CHART_DIR"), io.Discard)
	if err != nil || body.Context != runner.profile.Context {
		cancel()
		http.Error(w, "The deployment context could not be confirmed. Refresh the page and check the server profile.", http.StatusBadRequest)
		return
	}
	runner.profile.Namespace = body.Namespace
	deployment.mu.Lock()
	if deployment.run.Status == "running" {
		deployment.mu.Unlock()
		cancel()
		http.Error(w, "A Mojaloop deployment is already running.", http.StatusConflict)
		return
	}
	initial := sandboxDeploymentRun{Context: body.Context, Namespace: body.Namespace, Status: "running", Stage: "Starting sandbox deployment"}
	deployment.run = initial
	deployment.mu.Unlock()
	runner.onStage = func(stage string) {
		deployment.mu.Lock()
		deployment.run.Stage = stage
		deployment.mu.Unlock()
	}
	go func() {
		defer cancel()
		err := runner.install()
		deployment.mu.Lock()
		defer deployment.mu.Unlock()
		if err != nil {
			deployment.run.Status = "failed"
			deployment.run.Error = err.Error()
			if ctx.Err() != nil {
				deployment.run.Error = "The deployment was interrupted. Check the release status before trying again."
			}
			return
		}
		deployment.run.Status = "succeeded"
		deployment.run.Stage = "Both charts deployed. Provisioning and golden-path tests passed."
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(initial)
}
