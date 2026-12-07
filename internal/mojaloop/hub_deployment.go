package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type hubDeployment struct {
	environmentSettings
	InstallHub    bool             `json:"installHub"`
	InstallMCM    bool             `json:"installMCM"`
	SandboxMCM    bool             `json:"sandboxMCM"`
	MCMRoute      bool             `json:"mcmRoute"`
	OperatorGuard bool             `json:"operatorGuard"`
	Monitoring    bool             `json:"monitoring"`
	GrafanaURL    string           `json:"grafanaURL"`
	PKIDomain     string           `json:"pkiDomain"`
	Stages        []hubStageStatus `json:"stages"`
}

type hubStageStatus struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Action  string `json:"action,omitempty"`
}

type hubStage struct {
	name string
	run  func() error
}

type setupInputNeeded string

func (e setupInputNeeded) Error() string { return string(e) }

type vaultInputNeeded struct {
	action  string
	message setupInputNeeded
}

func (e vaultInputNeeded) Error() string { return e.message.Error() }
func (e vaultInputNeeded) Unwrap() error { return e.message }

func (d *dashboard) readHubDeployment() (hubDeployment, error) {
	var plan hubDeployment
	if d.environmentFile == "" {
		return plan, nil
	}
	raw, err := os.ReadFile(d.environmentFile + ".deployment")
	if errors.Is(err, os.ErrNotExist) {
		return plan, nil
	}
	if err != nil {
		return plan, err
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return plan, err
	}
	d.mu.Lock()
	active := d.latest.Component == "environment" && d.latest.State == "running"
	d.mu.Unlock()
	for i := range plan.Stages {
		if !active && plan.Stages[i].State == "running" {
			plan.Stages[i].State = "interrupted"
			plan.Stages[i].Message = "Run Deploy Hub again to check this step and continue."
		}
	}
	return plan, nil
}

func (d *dashboard) deployHub(ctx context.Context, req environmentRequest, progress func(string)) error {
	target := d.configuredCluster()
	target.toolkitURL = req.ToolkitURL
	stages := d.hubStages(ctx, target, req, progress)
	plan := hubDeployment{
		environmentSettings: req.environmentSettings, InstallHub: req.InstallHub, InstallMCM: req.InstallMCM,
		SandboxMCM: req.SandboxMCM, MCMRoute: req.MCMRoute, OperatorGuard: req.OperatorGuard,
		Monitoring: req.Monitoring, GrafanaURL: req.GrafanaURL, PKIDomain: req.PKIDomain,
	}
	for _, stage := range stages {
		plan.Stages = append(plan.Stages, hubStageStatus{Name: stage.name, State: "pending"})
	}
	for i, stage := range stages {
		status := &plan.Stages[i]
		status.State = "running"
		if err := writeSettings(d.environmentFile+".deployment", plan); err != nil {
			return fmt.Errorf("save Hub deployment status: %w", err)
		}
		progress(stage.name)
		err := stage.run()
		status.State = "complete"
		if err != nil {
			status.State = "failed"
			var input setupInputNeeded
			if errors.As(err, &input) {
				status.State = "needs input"
			}
			var vaultInput vaultInputNeeded
			if errors.As(err, &vaultInput) {
				status.Action = vaultInput.action
			}
			status.Message = err.Error()
			progress(stage.name + " · " + status.Message)
		}
		if saveErr := writeSettings(d.environmentFile+".deployment", plan); saveErr != nil {
			return errors.Join(err, fmt.Errorf("save Hub deployment status: %w", saveErr))
		}
		if err != nil {
			return err
		}
	}
	progress("Hub deployment complete")
	return nil
}

func (d *dashboard) hubStages(ctx context.Context, target cluster, req environmentRequest, progress func(string)) []hubStage {
	var stages []hubStage
	if req.InstallHub {
		stages = append(stages,
			hubStage{"Ubuntu and Kubernetes", func() error { return d.bootstrap.prepareCluster(ctx, progress, true) }},
			hubStage{"Example backend", func() error { return target.setup(ctx, deploymentRequest{Component: "example-backend"}, progress) }},
			hubStage{"Hub switch", func() error { return target.setup(ctx, deploymentRequest{Component: "core"}, progress) }},
		)
	} else {
		stages = append(stages, hubStage{"Existing Hub switch", func() error {
			releases, err := target.releases(ctx, target.namespace)
			if err != nil {
				return err
			}
			deployed, err := existingRelease(releases, target.switchRelease, "mojaloop")
			if err != nil {
				return err
			}
			if !deployed {
				return errors.New("no deployed Hub was found; select New sandbox Hub to install the example Hub")
			}
			return nil
		}})
	}
	stages = append(stages, hubStage{"Finance Portal", func() error { return target.setupFinance(ctx, progress) }})
	if req.ToolkitURL != "" {
		stages = append(stages, hubStage{"Testing Toolkit HTTPS settings", func() error {
			if err := target.applyToolkitURL(ctx, progress); err != nil {
				return err
			}
			return target.ensureToolkitBrowserRoute(ctx, req.ToolkitURL)
		}})
	}
	if req.SandboxMCM {
		stages = append(stages,
			hubStage{"Vault and certificate authority", func() error { return d.ensureHubVault(ctx, req, progress) }},
			hubStage{"Connection Manager database", func() error {
				releases, err := target.releases(ctx, mcmNamespace)
				if err != nil {
					return err
				}
				action, err := mcmReleaseAction(releases)
				if err == nil && action == "" {
					progress("Reusing the database of the existing Connection Manager")
					return nil
				}
				return target.setupMCMDatabase(ctx, true, req.MCMDBPassword, progress)
			}},
		)
	}
	if req.InstallMCM {
		stages = append(stages, hubStage{"Connection Manager and migration", func() error {
			return d.ensureEnvironmentMCM(ctx, d.configuredCluster(), req, progress)
		}})
	}
	if req.MCMRoute {
		stages = append(stages, hubStage{"Connection Manager routes", func() error { return target.ensureMCMIngress(ctx, req.MCMURL) }})
	}
	if req.Monitoring {
		stages = append(stages, hubStage{"Monitoring and Grafana", func() error {
			if err := target.setupMonitoring(ctx, hubMonitoring, progress); err != nil {
				return err
			}
			return d.configureGrafanaForward(ctx, req.GrafanaURL)
		}})
	}
	if req.KeepForward || req.MCMRoute || req.ToolkitURL != "" {
		stages = append(stages, hubStage{"Shared browser access", func() error {
			if err := waitForBrowserForward(ctx, d.forwards, "toolkit"); err != nil {
				return err
			}
			if req.MCMRoute {
				if err := verifyMCMForward(ctx, req.MCMURL); err != nil {
					return err
				}
			}
			if req.ToolkitURL != "" {
				if err := verifyBrowserRoute(ctx, req.ToolkitURL, "/api/config/user", "Testing Toolkit API", func(response *http.Response) bool {
					return response.StatusCode == http.StatusOK && strings.Contains(response.Header.Get("Content-Type"), "application/json")
				}); err != nil {
					return err
				}
			}
			return nil
		}})
	}
	return append(stages, hubStage{"Save browser access settings", func() error { return d.updateEnvironment(req.environmentSettings) }})
}

func (d *dashboard) ensureHubVault(ctx context.Context, req environmentRequest, progress func(string)) error {
	target := d.configuredCluster()
	cfg := target.vault
	if cfg.Address == "" {
		cfg = defaultVaultSettings()
		cfg.CASecret = mcmVaultTrustSecret
		services, err := target.serviceNames(ctx, vaultNamespace, "vault")
		if err != nil {
			return err
		}
		releases, err := target.releases(ctx, vaultNamespace)
		if err != nil {
			return err
		}
		action, err := releaseSetupAction(releases, vaultChart, vaultChart, vaultVersion)
		if err != nil {
			return err
		}
		if !services["vault"] || action == "upgrade" {
			if err := target.installK3sVault(ctx, progress); err != nil {
				return err
			}
			if err := target.waitForK3sVaultStatus(ctx, progress); err != nil {
				return err
			}
		}
	}
	health, err := target.checkVault(ctx, cfg.Address, cfg.CASecret)
	if err != nil {
		return err
	}
	var recovery sandboxVaultRecovery
	if d.vaultFile != "" {
		_, saved := os.Lstat(d.sandboxVaultRecoveryPath())
		_, pending := os.Lstat(d.sandboxVaultRecoveryPath() + ".pending")
		if health.state() == "Needs initialization" || !errors.Is(saved, os.ErrNotExist) || !errors.Is(pending, os.ErrNotExist) {
			uid, err := d.managedSandboxVault(ctx, target, cfg)
			if err != nil {
				return err
			}
			if uid != "" {
				recovery, err = d.sandboxVaultCredentials(ctx, target, cfg, health, uid, progress)
				if err != nil {
					return err
				}
				health, err = target.checkVault(ctx, cfg.Address, cfg.CASecret)
				if err != nil {
					return err
				}
			}
		}
	}
	if !strings.HasPrefix(health.state(), "Unsealed") {
		return vaultInputNeeded{"vault-recovery", setupInputNeeded("Vault status: " + health.state() + ". Use Initialize or unseal Vault, then resume deployment.")}
	}
	if target.vault.Address != "" {
		progress("Reusing the configured Vault")
		return d.revokeSandboxVaultToken(ctx, target, recovery)
	}
	token, domain := req.VaultToken, req.PKIDomain
	if recovery.Token != "" {
		token = recovery.Token
		if domain == "" {
			address, _ := url.Parse(req.MCMURL)
			if address != nil {
				domain = address.Hostname()
			}
		}
		if !dnsSubdomain(domain) || !strings.Contains(domain, ".") {
			return vaultInputNeeded{"vault-domain", "Enter a certificate DNS domain in Deploy Hub to configure the sandbox Vault issuer."}
		}
	}
	if token == "" {
		return vaultInputNeeded{"vault-token", "Vault is unsealed. Enter the Vault administrator token and certificate DNS domain in Deploy Hub to configure Connection Manager."}
	}
	if err := target.prepareVaultMCM(ctx, token, domain, progress); err != nil {
		return err
	}
	if err := d.connectConfiguredMCM(ctx, cfg, progress); err != nil {
		return err
	}
	return d.revokeSandboxVaultToken(ctx, target, recovery)
}

func (d *dashboard) configureGrafanaForward(ctx context.Context, address string) error {
	settings := d.monitoringAccess()
	if address != "" {
		settings.URL = address
	}
	settings.KeepForward = true
	if err := writeSettings(d.monitoringSettingsPath(), settings); err != nil {
		return fmt.Errorf("save Grafana browser access: %w", err)
	}
	return waitForBrowserForward(ctx, d.activeForwards(), "grafana")
}

func waitForBrowserForward(ctx context.Context, forwards *forwardManager, id string) error {
	status, ok := forwards.set(id, "start")
	if !ok {
		return fmt.Errorf("could not start browser access for %s", id)
	}
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		switch status.State {
		case "running":
			return nil
		case "failed", "stopped":
			return fmt.Errorf("%s browser access %s: %s", id, status.State, status.Error)
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("wait for %s browser access: %w", id, wait.Err())
		case <-ticker.C:
			for _, forward := range forwards.statuses() {
				if forward.ID == id {
					status = forward
					break
				}
			}
		}
	}
}
