package mojaloop

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

const financeRelease = "rasul-finance"
const financeChart = "finance-portal"
const financeVersion = "5.1.4"
const financeRepo = "https://mojaloop.github.io/charts/repo/"
const financeShell = financeRelease + "-reporting-hub-bop-shell"
const financePositions = financeRelease + "-reporting-hub-bop-positions-ui"

//go:embed finance-values.yaml
var financeValues []byte

func (c cluster) setupFinance(ctx context.Context, progress func(string)) error {
	progress("Checking the Hub and Finance Portal releases")
	releases, err := c.releases(ctx, c.namespace)
	if err != nil {
		return err
	}
	_, hub := c.hubDeploymentState(releases)
	if !hub {
		return errors.New("deploy the Hub switch before deploying Finance Portal")
	}
	for _, installed := range releases {
		if installed.Name != financeRelease {
			continue
		}
		if installed.Chart != financeChart+"-"+financeVersion {
			return fmt.Errorf("release %s already belongs to %s", financeRelease, installed.Chart)
		}
		switch installed.Status {
		case "deployed":
			progress("Finance Portal already deployed")
			return nil
		case "failed":
		default:
			return fmt.Errorf("Finance Portal release is %s; inspect Helm status before retrying", installed.Status)
		}
	}
	progress("Installing Mojaloop Finance Portal " + financeVersion + " and waiting for Financial Positions")
	_, err = c.run(ctx, financeValues, "helm", "--kubeconfig", c.kubeconfig, "--kube-context", c.context,
		"upgrade", "--install", financeRelease, financeChart, "--repo", financeRepo, "--version", financeVersion,
		"--namespace", c.namespace, "--values", "-", "--atomic", "--wait", "--hide-notes", "--timeout", c.timeout.String())
	if err != nil {
		return fmt.Errorf("deploy Finance Portal: %w", err)
	}
	progress("Finance Portal is ready in Rasul")
	return nil
}

var financeShellAsset = regexp.MustCompile(`^/(?:[a-zA-Z0-9_-]+\.[a-f0-9]{8,}\.js(?:\.map)?|images/[a-zA-Z0-9_.-]+)$`)
var financeRemoteAsset = regexp.MustCompile(`^/[a-zA-Z0-9_.-]+(?:/[a-zA-Z0-9_.-]+)*$`)
var financeParticipantPath = regexp.MustCompile(`^/participants/[a-zA-Z0-9_-]{2,30}/(accounts|limits)(?:/([0-9]+))?$`)

func (d *dashboard) financeWeb(w http.ResponseWriter, r *http.Request) {
	asset, service := r.URL.Path, financeShell
	switch {
	case asset == "/finance/" || asset == "/finance/positions" || strings.HasPrefix(asset, "/finance/positions/"):
		asset = "/index.html"
	case strings.HasPrefix(asset, "/finance/module/"):
		service = financePositions
		asset = strings.TrimPrefix(asset, "/finance/module")
		if !financeRemoteAsset.MatchString(asset) || path.Clean(asset) != asset {
			http.NotFound(w, r)
			return
		}
	case asset == "/config.json", asset == "/remotes.json", asset == "/runtime-env.js", financeShellAsset.MatchString(asset):
	default:
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	prefix := "/api/v1/namespaces/" + d.cluster.namespace + "/services/http:" + service + ":80/proxy"
	body, err := d.cluster.kubectl(ctx, nil, "--request-timeout=0", "get", "--raw", prefix+asset)
	if err != nil {
		http.Error(w, "Finance Portal is unavailable. Check its release in Rasul.", http.StatusBadGateway)
		return
	}
	contentType := mime.TypeByExtension(path.Ext(asset))
	if path.Ext(asset) == ".js" {
		contentType = "text/javascript; charset=utf-8"
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if asset == "/index.html" {
		// Kubernetes rewrites the shell's asset URLs to point at its service proxy.
		body = bytes.ReplaceAll(body, []byte(prefix+"/"), []byte("/"))
		// The pinned frontend evaluates bundled code and injects styles at runtime.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-eval'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(body)
}

func (d *dashboard) financeLedger(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimPrefix(r.URL.Path, "/finance/ledger")
	parts := financeParticipantPath.FindStringSubmatch(endpoint)
	var verb string
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet:
		if endpoint == "/participants" || (parts != nil && parts[2] == "") {
			verb = "get"
		}
	case http.MethodPut:
		if parts != nil && ((parts[1] == "limits" && parts[2] == "") || (parts[1] == "accounts" && parts[2] != "")) {
			verb = "replace"
		}
	case http.MethodPost:
		if parts != nil && parts[1] == "accounts" && parts[2] != "" {
			verb = "create"
			status = http.StatusAccepted
		}
	}
	if verb == "" || r.URL.RawQuery != "" || r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	args := []string{verb, "--raw", d.cluster.ledgerPath() + endpoint}
	var body []byte
	if verb != "get" {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil || len(bytes.TrimSpace(body)) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Central Ledger request body"})
			return
		}
		args = append(args, "-f", "-")
	}
	out, err := d.cluster.ledgerRequest(r.Context(), body, args...)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Central Ledger rejected the Finance Portal request."})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}
