package mojaloop

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type environmentSettings struct {
	ToolkitURL  string `json:"toolkitURL"`
	MCMURL      string `json:"mcmURL"`
	KeepForward bool   `json:"keepForward"`
}

func environmentPath(home string, c cluster) string {
	target := sha256.Sum256([]byte(strings.Join([]string{c.kubeconfig, c.context, c.namespace, c.switchRelease}, "\x00")))
	return filepath.Join(home, ".config", "rasul", fmt.Sprintf("environment-%x.json", target[:8]))
}

func readEnvironment(path string) (environmentSettings, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return environmentSettings{}, nil
	}
	var settings environmentSettings
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return settings, err
	}
	return settings, nil
}

func writeEnvironment(path string, settings environmentSettings) error {
	return writeSettings(path, settings)
}

func writeSettings(path string, settings any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".settings-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(settings)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (d *dashboard) environment() environmentSettings {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.environmentFile == "" {
		return environmentSettings{ToolkitURL: d.cluster.toolkitURL, MCMURL: d.mcmURL}
	}
	return d.savedEnvironment
}

func (d *dashboard) configuredCluster() cluster {
	target := d.cluster
	target.toolkitURL = d.environment().ToolkitURL
	d.mu.Lock()
	target.vault = d.vaultSettings
	d.mu.Unlock()
	return target
}

func (d *dashboard) updateEnvironment(settings environmentSettings) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := writeEnvironment(d.environmentFile, settings); err != nil {
		return err
	}
	d.savedEnvironment = settings
	return nil
}

func (d *dashboard) clearAutoForward() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	settings := d.savedEnvironment
	if !settings.KeepForward {
		return nil
	}
	settings.KeepForward = false
	if err := writeEnvironment(d.environmentFile, settings); err != nil {
		return err
	}
	d.savedEnvironment = settings
	return nil
}

func validateEnvironment(settings environmentSettings, dashboard publicOrigin) (environmentSettings, error) {
	toolkit, err := parsePublicOrigin(strings.TrimSpace(settings.ToolkitURL))
	if err != nil {
		return settings, errors.New("Testing Toolkit requires its own HTTPS origin")
	}
	mcm, err := parsePublicOrigin(strings.TrimSpace(settings.MCMURL))
	if err != nil {
		return settings, errors.New("Connection Manager requires its own HTTPS origin")
	}
	if (toolkit.host != "" && (toolkit.host == dashboard.host || toolkit.host == mcm.host)) ||
		(mcm.host != "" && mcm.host == dashboard.host) {
		return settings, errors.New("use distinct HTTPS addresses for Rasul, Testing Toolkit and Connection Manager")
	}
	settings.ToolkitURL, settings.MCMURL = toolkit.url, mcm.url
	return settings, nil
}

type environmentRequest struct {
	environmentSettings
	InstallHub    bool   `json:"installHub"`
	InstallMCM    bool   `json:"installMCM"`
	SandboxMCM    bool   `json:"sandboxMCM"`
	MCMValues     string `json:"mcmValues"`
	MCMRoute      bool   `json:"mcmRoute"`
	OperatorGuard bool   `json:"operatorGuard"`
}

func (d *dashboard) environmentConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		environmentSettings
		CanInstallHub bool `json:"canInstallHub"`
	}{d.environment(), d.bootstrap != nil})
}

func (d *dashboard) completeEnvironment(w http.ResponseWriter, r *http.Request) {
	var req environmentRequest
	if !decodeBoundedRequest(w, r, &req, 196608) || len(req.MCMValues) > 65536 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide valid environment settings and MCM values of up to 64 KiB"})
		return
	}
	if d.environmentFile == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "environment setup is unavailable"})
		return
	}
	settings, err := validateEnvironment(req.environmentSettings, d.publicOrigin)
	if err == nil && req.InstallHub && d.bootstrap == nil {
		err = errors.New("installing the example Hub requires the Ubuntu setup profile")
	}
	if err == nil && req.MCMRoute && (settings.MCMURL == "" || !req.OperatorGuard) {
		err = errors.New("provide an HTTPS Connection Manager address and confirm its operator access is protected before configuring ingress")
	}
	if err == nil && req.SandboxMCM && (!req.InstallMCM || settings.MCMURL == "" || !req.MCMRoute || !req.OperatorGuard || strings.TrimSpace(req.MCMValues) != "") {
		err = errors.New("sandbox MCM requires its protected HTTPS route and uses the dashboard’s built-in Helm values")
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.environmentSettings = settings
	d.startOperation(w, "environment", "", "Starting environment setup", func(ctx context.Context, progress func(string)) error {
		return d.applyEnvironment(ctx, req, progress)
	})
}

func (d *dashboard) applyEnvironment(ctx context.Context, req environmentRequest, progress func(string)) error {
	target := d.configuredCluster()
	target.toolkitURL = req.ToolkitURL
	if req.InstallHub {
		bootstrap := *d.bootstrap
		bootstrap.cluster = target
		if err := bootstrap.apply(ctx, progress); err != nil {
			return err
		}
	} else {
		progress("Checking the existing Mojaloop Hub")
		releases, err := target.releases(ctx, target.namespace)
		if err != nil {
			return err
		}
		deployed, err := existingRelease(releases, target.switchRelease, "mojaloop")
		if err != nil {
			return err
		}
		if !deployed {
			return errors.New("deploy a Hub release or select the example Hub installation before continuing")
		}
		if err := target.setupFinance(ctx, progress); err != nil {
			return err
		}
	}
	if req.ToolkitURL != "" {
		if err := target.applyToolkitURL(ctx, progress); err != nil {
			return fmt.Errorf("configure Testing Toolkit: %w", err)
		}
	}
	if req.InstallMCM {
		if err := d.ensureEnvironmentMCM(ctx, target, req, progress); err != nil {
			return err
		}
	}
	if req.MCMRoute {
		progress("Configuring the Connection Manager UI and API routes")
		if err := target.ensureMCMIngress(ctx, req.MCMURL); err != nil {
			return err
		}
	}
	if req.KeepForward || req.MCMRoute {
		progress("Starting the shared browser forward")
		if err := d.startEnvironmentForward(ctx); err != nil {
			return err
		}
	}
	if req.MCMRoute {
		progress("Checking that Connection Manager API requests return to the API service")
		if err := verifyMCMForward(ctx, req.MCMURL); err != nil {
			return err
		}
	}
	if err := d.updateEnvironment(req.environmentSettings); err != nil {
		return fmt.Errorf("save environment settings: %w", err)
	}
	progress("Environment setup complete. Browser settings saved.")
	return nil
}

func (d *dashboard) ensureEnvironmentMCM(ctx context.Context, target cluster, req environmentRequest, progress func(string)) error {
	releases, err := target.releases(ctx, mcmNamespace)
	if err != nil {
		return err
	}
	action, err := mcmReleaseAction(releases)
	if err != nil {
		return err
	}
	if action == "" {
		progress("Connection Manager release already deployed")
		return nil
	}
	if req.SandboxMCM {
		if target.vault.Address == "" {
			return errors.New("complete Set up MCM in Vault before installing Connection Manager with sandbox settings")
		}
		health, err := target.checkVault(ctx, target.vault.Address, target.vault.CASecret)
		if err != nil {
			return err
		}
		if health.state() != "Unsealed" && health.state() != "Unsealed standby" {
			return errors.New("unseal Vault before installing Connection Manager")
		}
		if err := target.setupMCMDatabase(ctx, true, "", progress); err != nil {
			return err
		}
		return target.setupMCMWithValues(ctx, target.sandboxMCMValues(req.MCMURL), progress)
	}
	if strings.TrimSpace(req.MCMValues) != "" {
		return target.setupMCMWithValues(ctx, req.MCMValues, progress)
	}
	path, err := d.mcmValuesPath()
	if err != nil {
		return errors.New("provide Connection Manager Helm values for its database, identity provider and PKI")
	}
	return target.setupMCM(ctx, path, progress)
}

func (d *dashboard) startEnvironmentForward(ctx context.Context) error {
	status, ok := d.forwards.set("toolkit", "start")
	if !ok {
		return errors.New("the shared browser forward could not be started")
	}
	deadline, done := context.WithTimeout(ctx, time.Minute)
	defer done()
	for {
		switch status.State {
		case "running":
			return nil
		case "failed", "stopped":
			return fmt.Errorf("shared browser forward %s: %s", status.State, status.Error)
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("wait for the shared browser forward: %w", deadline.Err())
		case <-time.After(500 * time.Millisecond):
			for _, forward := range d.forwards.statuses() {
				if forward.ID == "toolkit" {
					status = forward
					break
				}
			}
		}
	}
}
