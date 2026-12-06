package mojaloop

import (
	"bytes"
	"context"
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
			return d.cluster.setupMCMWithValues(ctx, *request.Values, progress)
		})
		return
	}
	values, err := d.mcmValuesPath()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	d.startOperation(w, "mcm", "", "Starting Connection Manager installation", func(ctx context.Context, progress func(string)) error {
		return d.cluster.setupMCM(ctx, values, progress)
	})
}

func (c cluster) setupMCMWithValues(ctx context.Context, values string, progress func(string)) error {
	dir, err := os.MkdirTemp("", "rasul-mcm-values-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0600); err != nil {
		return err
	}
	return c.setupMCM(ctx, path, progress)
}

func (d *dashboard) mcmValuesPath() (string, error) {
	if d.mcmValues == "" {
		return "", errors.New("start Rasul with -mcm-values to enable installation")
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
	path, err := localMojaloopFile("mcm-values", values)
	if err != nil {
		return err
	}
	progress("Checking existing Connection Manager releases")
	releases, err := c.releases(ctx, mcmNamespace)
	if err != nil {
		return err
	}
	exists, err := existingRelease(releases, mcmRelease, mcmChart)
	if err != nil {
		return err
	}
	if exists {
		progress("Connection Manager release already deployed")
		return nil
	}
	services, err := c.serviceNames(ctx, mcmNamespace, mcmLegacySvc, mcmFullName+"-api", mcmFullName+"-ui")
	if err != nil {
		return err
	}
	if len(services) != 0 {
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
		if err := os.WriteFile(template, private, 0600); err != nil {
			return err
		}
	}
	progress("Installing Connection Manager and waiting for its migration and workloads")
	if _, err := c.helm(ctx, "install", mcmRelease, chart, "--namespace", mcmNamespace, "--create-namespace",
		"--values", path, "--set-string", "fullnameOverride="+mcmFullName,
		"--wait", "--wait-for-jobs", "--hide-notes", "--timeout", c.timeout.String()); err != nil {
		return err
	}
	progress("Connection Manager installed in " + mcmNamespace)
	return nil
}

func privateMCMService(raw []byte) ([]byte, error) {
	nodePortType := []byte(`type: "NodePort"`)
	if bytes.Count(raw, nodePortType) != 1 || len(mcmNodePort.FindAllIndex(raw, -1)) != 1 {
		return nil, errors.New("the service template does not match the pinned Connection Manager chart")
	}
	raw = bytes.Replace(raw, nodePortType, []byte("type: ClusterIP"), 1)
	return mcmNodePort.ReplaceAll(raw, nil), nil
}
