package mojaloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	mcmNamespace = "mcm-test"
	mcmRelease   = "mcm"
	mcmChart     = "connection-manager"
	mcmVersion   = "17.2.0"
	mcmFullName  = "mcm-connection-manager"
	mcmLegacySvc = "mcm-operator"
	mcmChartSHA  = "71c82a03dae3285dd8df29a480bc8db5f91daff4f2941bd60fe818eb43502aad"
)

var mcmNodePort = regexp.MustCompile(`(?m)^[ \t]+nodePort: \{\{ \.ports\.nodePort \}\}[ \t]*\r?\n`)

func (c cluster) sandboxMCMValues(address string) string {
	values := map[string]any{
		"api": map[string]any{
			"url": address, "clientUrl": address,
			"switchId": c.switchRelease, "switchFQDN": c.switchService("ml-api-adapter-service"),
			"openid": map[string]bool{"enabled": false},
			"vault":  map[string]int{"signExpiryHours": 720},
		},
		"ui":      map[string]any{"oauth": map[string]bool{"enabled": false}},
		"ingress": map[string]bool{"enabled": false},
	}
	body, _ := json.Marshal(values)
	return string(body)
}

func (d *dashboard) installMCM(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Values *string `json:"values,omitempty"`
	}
	if !decodeBoundedRequest(w, r, &request, 196608) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Connection Manager installation request"})
		return
	}
	if request.Values != nil {
		if strings.TrimSpace(*request.Values) == "" || len(*request.Values) > 65536 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a Connection Manager Helm values file of up to 64 KiB"})
			return
		}
		d.startOperation(w, "mcm", "", "Starting Connection Manager installation", func(ctx context.Context, progress func(string)) error {
			return d.configuredCluster().setupMCMWithValues(ctx, *request.Values, progress)
		})
		return
	}
	values, err := d.mcmValuesPath()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	d.startOperation(w, "mcm", "", "Starting Connection Manager installation", func(ctx context.Context, progress func(string)) error {
		return d.configuredCluster().setupMCM(ctx, values, progress)
	})
}

func (c cluster) setupMCMWithValues(ctx context.Context, values string, progress func(string)) error {
	return c.applyMCMValues(ctx, values, nil, progress)
}

func (c cluster) applyMCMValues(ctx context.Context, values string, recovery *mcmRevision, progress func(string)) error {
	dir, err := os.MkdirTemp("", "rasul-mcm-values-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0600); err != nil {
		return err
	}
	return c.applyMCM(ctx, path, recovery, progress)
}

func (d *dashboard) mcmValuesPath() (string, error) {
	if d.mcmValues == "" {
		return "", errors.New("start AMDTK with -mcm-values to enable installation")
	}
	path, err := localMojaloopFile("mcm-values", d.mcmValues)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read mcm-values: %w", err)
	}
	return path, file.Close()
}

func (c cluster) setupMCM(ctx context.Context, values string, progress func(string)) error {
	return c.applyMCM(ctx, values, nil, progress)
}

func (c cluster) applyMCM(ctx context.Context, values string, recovery *mcmRevision, progress func(string)) error {
	path, err := localMojaloopFile("mcm-values", values)
	if err != nil {
		return err
	}
	progress("Checking existing Connection Manager releases")
	releases, err := c.releases(ctx, mcmNamespace)
	if err != nil {
		return err
	}
	action, err := mcmReleaseAction(releases)
	if recovery != nil {
		matches := false
		for _, item := range releases {
			if item.Name == mcmRelease && item.Chart == recovery.Chart && item.Status == recovery.Status {
				matches = true
				break
			}
		}
		if !matches {
			return errors.New("Connection Manager Helm state changed; refresh AMDTK before retrying")
		}
		action, err = "upgrade", nil
	}
	if err != nil {
		return err
	}
	if action == "" {
		progress("Connection Manager release already deployed")
		return nil
	}
	services, err := c.serviceNames(ctx, mcmNamespace, mcmLegacySvc, mcmFullName+"-api", mcmFullName+"-ui")
	if err != nil {
		return err
	}
	if services[mcmLegacySvc] || (action == "install" && len(services) != 0) {
		return errors.New("Connection Manager services already exist; inspect the current installation before installing a release")
	}

	dir, err := os.MkdirTemp("", "rasul-mcm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	progress("Preparing the pinned Connection Manager chart with private services")
	if _, err := c.helm(ctx, "pull", mcmChart, "--repo", mojaloopRepo, "--version", mcmVersion, "--destination", dir); err != nil {
		return err
	}
	archive := filepath.Join(dir, mcmChart+"-"+mcmVersion+".tgz")
	if err := verifyDownload(archive, mcmChartSHA); err != nil {
		return fmt.Errorf("verify Connection Manager chart: %w", err)
	}
	if _, err := c.run(ctx, nil, "tar", "-xzf", archive, "-C", dir); err != nil {
		return err
	}
	chart := filepath.Join(dir, mcmChart)
	for _, name := range []string{"api-service.yaml", "ui-service.yaml"} {
		template := filepath.Join(chart, "templates", name)
		raw, err := os.ReadFile(template)
		if err != nil {
			return err
		}
		private, err := privateMCMService(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if name == "api-service.yaml" {
			private, err = distinctMCMMetricsPort(private)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		if err := os.WriteFile(template, private, 0600); err != nil {
			return err
		}
	}
	uiDeployment := filepath.Join(chart, "templates", "ui-deployment.yaml")
	raw, err := os.ReadFile(uiDeployment)
	if err != nil {
		return err
	}
	ui, err := mcmUIAuthFlag(raw)
	if err != nil {
		return err
	}
	ui, err = addMCMCertificateValidationUI(ui)
	if err != nil {
		return err
	}
	if err := os.WriteFile(uiDeployment, ui, 0600); err != nil {
		return err
	}
	apiDeployment := filepath.Join(chart, "templates", "api-deployment.yaml")
	apiTemplate, err := os.ReadFile(apiDeployment)
	if err != nil {
		return err
	}
	if c.vault.CASecret != "" {
		apiTemplate, err = addMCMVaultCAMount(apiTemplate, c.vault.CASecret)
		if err != nil {
			return err
		}
	}
	apiTemplate, err = addMCMOnboardingCompatibility(apiTemplate)
	if err != nil {
		return err
	}
	if err := os.WriteFile(apiDeployment, apiTemplate, 0600); err != nil {
		return err
	}
	// Give each attempt its own idempotent migration Job. A failed Job or a
	// change to its database configuration must not block a new revision.
	helpers := filepath.Join(chart, "templates", "_helpers.tpl")
	source, err := os.ReadFile(helpers)
	if err != nil {
		return err
	}
	old := []byte(`dict "image" .Values.api.image.version "migrations" .Values.migrations`)
	if bytes.Count(source, old) != 1 {
		return errors.New("the migration Job does not match the pinned Connection Manager chart")
	}
	migration := bytes.Replace(source, old, append(bytes.Clone(old), []byte(` "revision" .Release.Revision`)...), 1)
	if err := os.WriteFile(helpers, migration, 0600); err != nil {
		return err
	}
	args := []string{action, mcmRelease, chart, "--namespace", mcmNamespace,
		"--values", path, "--set-string", "fullnameOverride=" + mcmFullName,
		"--wait", "--wait-for-jobs", "--hide-notes", "--timeout", c.timeout.String()}
	dbArgs, err := c.mcmDBHelmArgs(ctx)
	if err != nil {
		return err
	}
	args = append(args, dbArgs...)
	if c.vault.Address != "" {
		args = append(args, c.vault.helmArgs()...)
	}
	if action == "install" {
		progress("Installing Connection Manager and waiting for its migration and workloads")
		args = append(args, "--create-namespace")
	} else {
		progress("Retrying the failed Connection Manager release")
	}
	if recovery != nil {
		if err := c.prepareMCMRetry(ctx, *recovery, progress); err != nil {
			return err
		}
	}
	if _, err := c.helm(ctx, args...); err != nil {
		return err
	}
	progress("Connection Manager installed in " + mcmNamespace)
	return nil
}

func mcmReleaseAction(releases []release) (string, error) {
	for _, item := range releases {
		if item.Name != mcmRelease {
			continue
		}
		if !item.isChart(mcmChart) {
			return "", fmt.Errorf("release %s already belongs to %s", item.Name, item.Chart)
		}
		if item.Status == "deployed" {
			return "", nil
		}
		if item.Status == "failed" && item.Chart == mcmChart+"-"+mcmVersion {
			return "upgrade", nil
		}
		if mcmPending(item.Status) && item.Chart == mcmChart+"-"+mcmVersion {
			return "", fmt.Errorf("Connection Manager Helm is %s; use Repair Connection Manager in Browser access if the operation was interrupted", item.Status)
		}
		return "", fmt.Errorf("release %s is %s with chart %s; inspect Helm before retrying", item.Name, item.Status, item.Chart)
	}
	return "install", nil
}

func privateMCMService(raw []byte) ([]byte, error) {
	nodePortType := []byte(`type: "NodePort"`)
	if bytes.Count(raw, nodePortType) != 1 || len(mcmNodePort.FindAllIndex(raw, -1)) != 1 {
		return nil, errors.New("the service template does not match the pinned Connection Manager chart")
	}
	raw = bytes.Replace(raw, nodePortType, []byte("type: ClusterIP"), 1)
	return mcmNodePort.ReplaceAll(raw, nil), nil
}

func distinctMCMMetricsPort(raw []byte) ([]byte, error) {
	old := []byte("- name: http\n      port: {{ .ports.metricsServerPort }}")
	if bytes.Count(raw, old) != 1 {
		return nil, errors.New("the metrics port does not match the pinned Connection Manager chart")
	}
	fixed := []byte("- name: {{ ternary \"http-metrics\" \"metrics\" (eq .ports.portName \"metrics\") }}\n      port: {{ .ports.metricsServerPort }}")
	return bytes.Replace(raw, old, fixed, 1), nil
}

func mcmUIAuthFlag(raw []byte) ([]byte, error) {
	old := []byte("name: AUTH_ENABLED\n              value: {{ .enabled | quote }}")
	if bytes.Count(raw, old) != 1 {
		return nil, errors.New("the UI authentication flag does not match the pinned Connection Manager chart")
	}
	// The MCM frontend compares this string to uppercase FALSE.
	fixed := []byte("name: AUTH_ENABLED\n              value: {{ printf \"%v\" .enabled | upper | quote }}")
	return bytes.Replace(raw, old, fixed, 1), nil
}
