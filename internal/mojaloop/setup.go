package mojaloop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const hubVersion = "16.0.0"
const simulatorVersion = "15.2.0"
const managedLabel = "rasul.mojaloop.io/dfsp"
const dfspRelease = "dfsp"
const simulatorChart = "mojaloop-simulator"

var dfspID = regexp.MustCompile("^[a-z0-9]{2,30}$")
var nginxClass = regexp.MustCompile("(?m)^([ \t]*className:)[ \t]*\"nginx\"[ \t]*\r?$")

type commandRunner func(context.Context, []byte, string, ...string) ([]byte, error)

func runCommand(ctx context.Context, input []byte, program string, args ...string) ([]byte, error) {
	cmd := subprocess(ctx, program, args...)
	cmd.Stdin = bytes.NewReader(input)
	if logLine := operationLogger(ctx); logLine != nil && loggableCommand(program, args) {
		return commandWithLogs(cmd, program, logLine)
	}
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) != 0 {
			return nil, fmt.Errorf("%s: %.1600s", program, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("%s: %w", program, err)
	}
	return output, nil
}

func findTool(program string) (string, error) {
	path, err := exec.LookPath(program)
	if errors.Is(err, exec.ErrNotFound) && runtime.GOOS == "linux" && !strings.ContainsRune(program, '/') {
		return exec.LookPath(filepath.Join("/usr/local/bin", program))
	}
	return path, err
}

func subprocess(ctx context.Context, program string, args ...string) *exec.Cmd {
	if path, err := findTool(program); err == nil {
		program = path
	}
	cmd := exec.CommandContext(ctx, program, args...)
	if filepath.Base(program) == "helm" && len(args) >= 6 && args[0] == "--kubeconfig" &&
		(args[4] == "install" || args[4] == "upgrade") && args[5] == mcmRelease && runtime.GOOS != "windows" {
		// Let Helm record a canceled install or upgrade before forcibly stopping it.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 15 * time.Second
	}
	env := cmd.Environ()
	cmd.Env = make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "RASUL_PASSWORD") && !strings.EqualFold(key, "RASUL_KEYCLOAK_CLIENT_SECRET") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	return cmd
}

type cluster struct {
	kubeconfig, context, namespace, switchRelease, backendRelease string
	toolkitURL                                                    string
	vault                                                         vaultSettings
	timeout                                                       time.Duration
	run                                                           commandRunner
}

type release struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
	Chart     string `json:"chart"`
}

type deploymentRequest struct {
	Component string `json:"component"`
	DFSP      string `json:"dfsp"`
	Callbacks bool   `json:"callbacks"`

	sandboxCurrency string
}

func (r deploymentRequest) validate() error {
	switch r.Component {
	case "simulator":
		if !dfspID.MatchString(r.DFSP) {
			return errors.New("use the onboarded DFSP ID with 2–30 lowercase letters or digits")
		}
	case "core", "example-backend":
		if r.DFSP != "" || r.Callbacks {
			return errors.New("DFSP options are only available for simulator deployments")
		}
	default:
		return errors.New("select a supported Mojaloop component")
	}
	return nil
}

func (c cluster) helm(ctx context.Context, args ...string) ([]byte, error) {
	return c.run(ctx, nil, "helm", append([]string{"--kubeconfig", c.kubeconfig, "--kube-context", c.context}, args...)...)
}

func (c cluster) kubectl(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	return c.run(ctx, input, "kubectl", append([]string{"--kubeconfig", c.kubeconfig, "--context", c.context, "--request-timeout=20s"}, args...)...)
}

func (c cluster) ensureServiceNamespace(ctx context.Context, namespace string) error {
	out, err := c.kubectl(ctx, nil, "get", "namespace", namespace, "--ignore-not-found", "-o", "name")
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return err
	}
	if _, err := c.kubectl(ctx, nil, "create", "namespace", namespace); err != nil {
		return fmt.Errorf("create namespace %s: %w", namespace, err)
	}
	return nil
}

func (c cluster) releases(ctx context.Context, namespace string) ([]release, error) {
	scope := []string{"--all-namespaces"}
	if namespace != "" {
		scope = []string{"--namespace", namespace}
	}
	out, err := c.helm(ctx, append([]string{"list", "--all", "-o", "json"}, scope...)...)
	if err != nil {
		return nil, err
	}
	var releases []release
	if err := json.Unmarshal(out, &releases); err != nil {
		return nil, fmt.Errorf("read Helm releases: %w", err)
	}
	return releases, nil
}

func existingRelease(releases []release, name, chart string) (bool, error) {
	for _, candidate := range releases {
		if candidate.Name != name {
			continue
		}
		if !candidate.isChart(chart) {
			return false, fmt.Errorf("release %s already belongs to %s", name, candidate.Chart)
		}
		if candidate.Status != "deployed" {
			return false, fmt.Errorf("release %s is %s; inspect helm status before retrying", name, candidate.Status)
		}
		return true, nil
	}
	return false, nil
}

func (r release) isChart(chart string) bool {
	version, found := strings.CutPrefix(r.Chart, chart+"-")
	return found && chartVersion.MatchString(version)
}

func releaseSetupAction(releases []release, name, chart, version string) (string, error) {
	for _, item := range releases {
		if item.Name == name && item.Chart == chart+"-"+version && item.Status == "failed" {
			return "upgrade", nil
		}
	}
	deployed, err := existingRelease(releases, name, chart)
	if err != nil || deployed {
		return "", err
	}
	return "install", nil
}

func (c cluster) setup(ctx context.Context, req deploymentRequest, progress func(string)) error {
	if req.Component == "simulator" {
		return c.setupSimulator(ctx, req, progress)
	}
	name, chart := c.backendRelease, "example-mojaloop-backend"
	if req.Component == "core" {
		name, chart = c.switchRelease, "mojaloop"
	}
	progress("Checking Helm releases")
	releases, err := c.releases(ctx, c.namespace)
	if err != nil {
		return err
	}
	action, err := releaseSetupAction(releases, name, chart, hubVersion)
	if err != nil {
		return err
	}
	if action == "" {
		progress("Release already deployed")
		return nil
	}

	values := [][]byte{[]byte(backendValues)}
	if req.Component == "core" {
		ready, err := existingRelease(releases, c.backendRelease, "example-mojaloop-backend")
		if err != nil {
			return err
		}
		if !ready {
			return errors.New("deploy the example backend first")
		}
		progress("Preparing Hub chart values for K3s")
		raw, err := c.helm(ctx, "show", "values", chart, "--repo", mojaloopRepo, "--version", hubVersion)
		if err != nil {
			return err
		}
		values, err = hubValues(raw)
		if err != nil {
			return err
		}
		if c.toolkitURL != "" {
			values = append(values, toolkitValues(c.toolkitURL))
		}
	}
	progress("Applying " + name + " and waiting for Kubernetes")
	if err := c.install(ctx, action, c.namespace, name, req.Component, hubVersion, values...); err != nil {
		return err
	}
	progress("Release " + name + " deployed in " + c.namespace)
	return nil
}

func hubValues(raw []byte) ([][]byte, error) {
	old := []byte("image: bitnami/mongodb:6.0.1")
	if !bytes.Contains(raw, old) || !nginxClass.Match(raw) {
		return nil, errors.New("the pinned Hub chart does not match the sandbox values profile")
	}
	patched := bytes.ReplaceAll(raw, old, []byte("image: docker.io/bitnamilegacy/mongodb:7.0.5-debian-11-r6"))
	patched = nginxClass.ReplaceAll(patched, []byte("$1 \"traefik\""))
	return [][]byte{patched, []byte(traefikValues)}, nil
}

func (c cluster) install(ctx context.Context, action, namespace, name, component, version string, values ...[]byte) error {
	dir, err := os.MkdirTemp("", "rasul-mojaloop-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	paths := make([]string, len(values))
	for i, value := range values {
		paths[i] = filepath.Join(dir, fmt.Sprintf("values-%d.yaml", i))
		if err := os.WriteFile(paths[i], value, 0600); err != nil {
			return err
		}
	}
	o := mojaloopOptions{
		component: component, version: version, release: name, namespace: namespace,
		kubeconfig: c.kubeconfig, kubeContext: c.context, values: paths[0], timeout: c.timeout,
	}
	args, err := o.helmArgs()
	if err != nil {
		return err
	}
	args = append([]string{action}, args[2:]...)
	args = append(args, "--hide-notes")
	for _, path := range paths[1:] {
		args = append(args, "--values", path)
	}
	_, err = c.run(ctx, nil, "helm", args...)
	return err
}

func (c cluster) setupSimulator(ctx context.Context, req deploymentRequest, progress func(string)) error {
	namespace := "dfsp-" + req.DFSP
	if namespace == c.namespace {
		return errors.New("the DFSP namespace conflicts with the Hub namespace")
	}
	progress("Checking the Hub and DFSP namespace")
	hubReleases, err := c.releases(ctx, c.namespace)
	if err != nil {
		return err
	}
	ready, err := existingRelease(hubReleases, c.switchRelease, "mojaloop")
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("deploy the Hub switch before deploying a simulator")
	}
	if err := c.checkSimulatorParticipant(ctx, req.DFSP); err != nil {
		return err
	}

	if req.sandboxCurrency != "" {
		if _, err := c.managedNamespace(ctx, req.DFSP, namespace); err != nil {
			return err
		}
		if err := c.prepareSandboxLedger(ctx, req.DFSP, req.sandboxCurrency, progress); err != nil {
			return err
		}
	}
	if req.Callbacks {
		if _, err := c.planCallbacks(ctx, req.DFSP, namespace); err != nil {
			return err
		}
	}
	if err := c.ensureNamespace(ctx, req.DFSP, namespace); err != nil {
		return err
	}
	releases, err := c.releases(ctx, namespace)
	if err != nil {
		return err
	}
	action, err := releaseSetupAction(releases, dfspRelease, simulatorChart, simulatorVersion)
	if err != nil {
		return err
	}
	if action != "" {
		progress("Preparing a private simulator namespace and signing key")
		if err := c.prepareSimulator(ctx, namespace); err != nil {
			return err
		}
		progress("Deploying the adapter, simulator and Redis")
		values := fmt.Sprintf(simulatorValues, req.DFSP,
			c.switchService("account-lookup-service"), c.switchService("quoting-service"),
			c.switchService("ml-api-adapter-service"), c.switchService("transaction-requests-service"))
		if err := c.install(ctx, action, namespace, dfspRelease, "simulator", simulatorVersion, []byte(values)); err != nil {
			return err
		}
	}
	if req.Callbacks {
		progress("Connecting Hub callbacks to the adapter")
		if err := c.connectCallbacks(ctx, req.DFSP, namespace); err != nil {
			return fmt.Errorf("adapter deployed; callback registration incomplete: %w", err)
		}
	}
	progress("Adapter and simulator deployed in " + namespace)
	return nil
}

func (c cluster) checkSimulatorParticipant(ctx context.Context, id string) error {
	realRecord, err := c.kubectl(ctx, nil, "-n", c.namespace, "get", "configmap", realDFSPRecordName(id), "--ignore-not-found", "-o", "name")
	if err != nil {
		return fmt.Errorf("check the participant's adapter type: %w", err)
	}
	if len(bytes.TrimSpace(realRecord)) != 0 {
		return errors.New("this participant is registered as a real DFSP and requires a real adapter")
	}
	return nil
}

func (c cluster) switchService(component string) string {
	return c.switchRelease + "-" + component + "." + c.namespace + ".svc.cluster.local"
}

func (c cluster) ensureNamespace(ctx context.Context, dfsp, namespace string) error {
	exists, err := c.managedNamespace(ctx, dfsp, namespace)
	if err != nil || exists {
		return err
	}
	manifest := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: \"%s\"\n", namespace, managedLabel, dfsp)
	_, err = c.kubectl(ctx, []byte(manifest), "create", "-f", "-", "-o", "name")
	return err
}

type dfspNamespace struct {
	Metadata struct {
		Name   string
		Labels map[string]string
	}
	Status struct{ Phase string }
}

func (n dfspNamespace) managedFor(dfsp string) bool {
	return n.Metadata.Labels[managedLabel] == dfsp && n.Status.Phase == "Active"
}

func (c cluster) managedNamespace(ctx context.Context, dfsp, namespace string) (bool, error) {
	raw, err := c.kubectl(ctx, nil, "get", "namespace", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return false, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	var namespaceInfo dfspNamespace
	if err := json.Unmarshal(raw, &namespaceInfo); err != nil {
		return false, fmt.Errorf("inspect namespace: %w", err)
	}
	if !namespaceInfo.managedFor(dfsp) {
		return false, fmt.Errorf("namespace %s already exists and is not an active AMDTK namespace for %s", namespace, dfsp)
	}
	return true, nil
}

func (c cluster) prepareSimulator(ctx context.Context, namespace string) error {
	policy := fmt.Sprintf(simulatorPolicy, c.namespace)
	if _, err := c.kubectl(ctx, []byte(policy), "--namespace", namespace, "apply", "-f", "-"); err != nil {
		return err
	}
	return c.ensureDFSPSigningKey(ctx, namespace)
}

func (c cluster) ensureDFSPSigningKey(ctx context.Context, namespace string) error {
	found, err := c.kubectl(ctx, nil, "--namespace", namespace, "get", "secret", "dfsp-jws", "--ignore-not-found", "-o", "name")
	if err != nil || len(bytes.TrimSpace(found)) != 0 {
		return err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate DFSP signing key: %w", err)
	}
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	secret := fmt.Sprintf("apiVersion: v1\nkind: Secret\nmetadata:\n  name: dfsp-jws\ndata:\n  private.key: %s\n", base64.StdEncoding.EncodeToString(privateKey))
	if _, err := c.kubectl(ctx, []byte(secret), "--namespace", namespace, "create", "-f", "-", "-o", "name"); err != nil {
		return errors.New("could not create the DFSP signing secret")
	}
	return nil
}
