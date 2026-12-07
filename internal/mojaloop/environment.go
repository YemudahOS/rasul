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
		return settings, errors.New("use distinct HTTPS addresses for AMDTK, Testing Toolkit and Connection Manager")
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
	Monitoring    bool   `json:"monitoring"`
	GrafanaURL    string `json:"grafanaURL"`
	VaultToken    string `json:"vaultToken"`
	PKIDomain     string `json:"pkiDomain"`
	MCMDBPassword string `json:"mcmDBPassword"`
}

func (d *dashboard) environmentConfig(w http.ResponseWriter, _ *http.Request) {
	plan, err := d.readHubDeployment()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read the saved Hub deployment"})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		environmentSettings
		CanInstallHub     bool          `json:"canInstallHub"`
		ManagedVaultSetup bool          `json:"managedVaultSetup"`
		Deployment        hubDeployment `json:"deployment"`
		GrafanaURL        string        `json:"grafanaURL"`
	}{d.environment(), d.bootstrap != nil, d.bootstrap != nil && d.vaultFile != "", plan, d.monitoringURL()})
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
	if err == nil {
		req.GrafanaURL, err = d.validateMonitoringOrigin(req.GrafanaURL, settings)
	}
	req.PKIDomain = strings.ToLower(strings.TrimSpace(req.PKIDomain))
	if err == nil && req.VaultToken != "" && (len(req.VaultToken) < 8 || !mcmRequestToken(req.VaultToken) || req.PKIDomain == "") {
		err = errors.New("enter a Vault administrator token and valid certificate DNS domain")
	}
	if err == nil && req.PKIDomain != "" && (!dnsSubdomain(req.PKIDomain) || !strings.Contains(req.PKIDomain, ".")) {
		err = errors.New("enter a valid certificate DNS domain")
	}
	if err == nil && (len(req.MCMDBPassword) > 512 || strings.ContainsAny(req.MCMDBPassword, "\r\n\x00") ||
		(req.MCMDBPassword != "" && !req.SandboxMCM)) {
		err = errors.New("enter a valid existing Hub MySQL password for sandbox MCM")
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.environmentSettings = settings
	d.startOperation(w, "environment", "", "Starting Hub deployment", func(ctx context.Context, progress func(string)) error {
		return d.deployHub(ctx, req, progress)
	})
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
		progress("Checking the existing Connection Manager API and UI workloads")
		for _, component := range []string{"api", "ui"} {
			if _, err := target.kubectl(ctx, nil, "--namespace", mcmNamespace, "rollout", "status",
				"deployment/"+mcmFullName+"-"+component, "--timeout=2m", "--request-timeout=130s"); err != nil {
				return fmt.Errorf("Connection Manager %s workload is unavailable: %w", component, err)
			}
		}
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
		return target.setupMCMWithValues(ctx, target.sandboxMCMValues(req.MCMURL), progress)
	}
	if strings.TrimSpace(req.MCMValues) != "" {
		return target.setupMCMWithValues(ctx, req.MCMValues, progress)
	}
	path, err := d.mcmValuesPath()
	if err != nil {
		if action == "upgrade" {
			return target.retryMCM(ctx, progress)
		}
		return errors.New("provide Connection Manager Helm values for its database, identity provider and PKI")
	}
	return target.setupMCM(ctx, path, progress)
}
