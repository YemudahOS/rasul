package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const sandboxRepo = "https://mojaloop.io/helm/repo"

func (r sandboxRunner) charts() []sandboxChart {
	return []sandboxChart{
		{name: "example-mojaloop-backend", release: "mojaloop-backend", values: r.profile.BackendValues},
		{name: "mojaloop", release: "mojaloop", values: r.profile.CoreValues},
	}
}

func (r sandboxRunner) chartArgs(chart sandboxChart) []string {
	if r.chartDir != "" {
		return []string{filepath.Join(r.chartDir, chart.name+"-"+mojaloopVersion+".tgz"), "--values", chart.values}
	}
	return []string{chart.name, "--repo", sandboxRepo, "--version", mojaloopVersion, "--values", chart.values}
}

func (r sandboxRunner) plan(version string) ([]sandboxPlan, error) {
	var plans []sandboxPlan
	for _, chart := range r.charts() {
		args := append([]string{"template", chart.release}, r.chartArgs(chart)...)
		if version != "" {
			args = append(args, "--kube-version", version)
		}
		data, err := r.helmCommand(args...).Output()
		if err != nil {
			return nil, fmt.Errorf("render %s: %w; run helm template privately for chart diagnostics", chart.release, err)
		}
		plan, err := decodeSandboxPlan(chart.release, data)
		if err != nil {
			return nil, fmt.Errorf("render %s: %w", chart.release, err)
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func (r sandboxRunner) report(label string, cmd *exec.Cmd) error {
	fmt.Fprintln(r.output, label)
	cmd.Stdout, cmd.Stderr = r.output, r.output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func (r sandboxRunner) stage(label string) {
	if r.onStage != nil {
		r.onStage(label)
	}
}

func (r sandboxRunner) status() error {
	err := errors.Join(
		r.report("Helm releases", r.helmCommand("list", "--all")),
		r.report("Workloads and storage", r.kube("get", "deployments,statefulsets,jobs,pods,pvc", "-o", "wide")),
		r.report("Kubernetes warnings", r.kube("get", "events", "--field-selector=type=Warning", "--sort-by=.lastTimestamp")),
	)
	if results, statusErr := r.coreTestResults(); statusErr == nil {
		running := false
		for _, phase := range results {
			if phase == "Running" {
				running = true
			}
		}
		for _, name := range sandboxTests {
			phase, exists := results[name]
			switch {
			case !exists && running:
				phase = "Temporarily absent from Helm's filtered test record"
			case !exists:
				phase = "Hook missing"
			case phase == "":
				phase = "No run recorded"
			}
			fmt.Fprintf(r.output, "%s: %s\n", name, phase)
			if exists && results[name] != "" {
				r.reportTestProgress(name)
			}
		}
	}
	return err
}

var sandboxTestProgress = regexp.MustCompile(`\[\s*\d+ passed,\s*\d+ skipped,\s*\d+ failed of\s*\d+\s*\]`)
var sandboxLogColor = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var sandboxReportCount = regexp.MustCompile(`│\s*(Total assertions|Passed assertions|Failed assertions)\s*│\s*(\d+)\s*│`)

func (r sandboxRunner) reportTestProgress(name string) {
	data, err := r.kube("logs", "pod/"+name, "--tail=40").Output()
	if err != nil {
		return
	}
	data = sandboxLogColor.ReplaceAll(data, nil)
	if counts := sandboxReportCount.FindAllSubmatch(data, -1); len(counts) > 0 {
		for _, count := range counts {
			fmt.Fprintf(r.output, "  %s: %s\n", count[1], count[2])
		}
		return
	}
	progress := sandboxTestProgress.FindAll(data, -1)
	if len(progress) > 0 {
		fmt.Fprintf(r.output, "  %s\n", progress[len(progress)-1])
	}
}

func (r sandboxRunner) check() error {
	var checks []error
	for _, check := range []struct {
		label string
		cmd   *exec.Cmd
	}{
		{"Kubernetes versions", r.kube("version")},
		{"Node allocatable resources and pressure", r.kube("describe", "nodes")},
		{"Storage classes", r.kube("get", "storageclass")},
		{"Namespace creation permission", r.kube("auth", "can-i", "create", "namespaces")},
		{"Helm metadata permission", r.kube("auth", "can-i", "list", "secrets")},
	} {
		checks = append(checks, r.report(check.label, check.cmd))
	}
	if err := r.report("Node usage (when Metrics API is available)", r.kube("top", "nodes")); err != nil {
		fmt.Fprintln(r.output, "Live resource usage unavailable.")
	}
	return errors.Join(checks...)
}

func (r sandboxRunner) checkProfile() error {
	version, err := r.serverVersion()
	if err != nil {
		return fmt.Errorf("read Kubernetes version: %w", err)
	}
	plans, err := r.plan(version)
	if err != nil {
		return err
	}
	return r.checkReadiness(plans)
}

func (r sandboxRunner) checkReadiness(plans []sandboxPlan) error {
	return errors.Join(
		validateSandboxPlan(plans, r.profile.Namespace),
		r.check(),
		r.checkSchedulableNode(),
		r.checkInstallPermissions(plans),
		r.checkStorage(plans),
	)
}

var sandboxTests = []string{"mojaloop-ml-ttk-test-setup", "mojaloop-ml-ttk-test-val-gp"}

type sandboxHookResult struct {
	Name    string
	Events  []string
	LastRun struct{ Phase string } `json:"last_run"`
}

func (r sandboxRunner) coreTestResults() (map[string]string, error) {
	data, err := r.helmCommand("status", "mojaloop", "-o", "json").Output()
	if err != nil {
		return nil, err
	}
	var status struct{ Hooks []sandboxHookResult }
	if err := json.Unmarshal(data, &status); err != nil {
		return nil, err
	}
	results := make(map[string]string)
	for _, hook := range status.Hooks {
		for _, event := range hook.Events {
			if event == "test" {
				results[hook.Name] = hook.LastRun.Phase
			}
		}
	}
	return results, nil
}

func validateSandboxPlan(plans []sandboxPlan, namespace string) error {
	tests := map[string]bool{}
	for _, plan := range plans {
		for _, object := range plan.Objects {
			name := object.Metadata.Name
			if object.Metadata.Namespace != "" && object.Metadata.Namespace != namespace {
				return fmt.Errorf("%s %s targets another namespace", object.Kind, name)
			}
			switch object.Kind {
			case "Secret", "ConfigMap", "ServiceAccount", "Role", "RoleBinding", "PersistentVolumeClaim", "Deployment", "StatefulSet", "Job", "Pod", "PodDisruptionBudget", "NetworkPolicy":
			case "Service":
				if (object.Spec.Type != "" && object.Spec.Type != "ClusterIP") || len(object.Spec.ExternalIPs) != 0 {
					return fmt.Errorf("sandbox service %s must be internal", name)
				}
			default:
				return fmt.Errorf("sandbox does not permit %s %s", object.Kind, name)
			}
			if plan.Release == "mojaloop" && (object.Kind == "Pod" || object.Kind == "Job") && object.Hook == "test" {
				tests[name] = true
			}
		}
	}
	for _, name := range sandboxTests {
		if !tests[name] {
			return fmt.Errorf("required test hook %s is missing", name)
		}
	}
	return nil
}

func (r sandboxRunner) serverVersion() (string, error) {
	data, err := r.kube("version", "-o", "json").Output()
	if err != nil {
		return "", err
	}
	var result struct {
		ServerVersion struct{ GitVersion string }
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", err
	}
	if result.ServerVersion.GitVersion == "" {
		return "", errors.New("Kubernetes server version unavailable")
	}
	return result.ServerVersion.GitVersion, nil
}

func (r sandboxRunner) verifyImages(plans []sandboxPlan) error {
	client := &http.Client{Timeout: 15 * time.Second}
	checked := map[string]bool{}
	var failures []error
	for _, plan := range plans {
		for _, image := range plan.Images {
			if err := r.ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			if checked[image] {
				continue
			}
			checked[image] = true
			if err := r.verifyImage(client, image); err != nil {
				fmt.Fprintf(r.output, "Image check failed for %s: %v\n", image, err)
				failures = append(failures, fmt.Errorf("manifest unavailable for %s: %w", image, err))
			} else {
				fmt.Fprintf(r.output, "Registry manifest accessible for %s\n", image)
			}
		}
	}
	return errors.Join(failures...)
}

func (r sandboxRunner) verifyImage(client *http.Client, image string) error {
	first, _, hasSlash := strings.Cut(image, "/")
	if hasSlash && first != "docker.io" && (strings.ContainsAny(first, ".:") || first == "localhost") {
		data, err := exec.CommandContext(r.ctx, "docker", "buildx", "imagetools", "inspect", image).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(data)))
		}
		return nil
	}
	repository := strings.TrimPrefix(image, "docker.io/")
	reference := "latest"
	if name, digest, ok := strings.Cut(repository, "@"); ok {
		repository, reference = name, digest
	} else if name, tag, ok := strings.Cut(repository, ":"); ok {
		repository, reference = name, tag
	}
	if !strings.Contains(repository, "/") {
		repository = "library/" + repository
	}
	query := url.Values{"service": {"registry.docker.io"}, "scope": {"repository:" + repository + ":pull"}}
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, "https://auth.docker.io/token?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Docker Hub token request returned %s", response.Status)
	}
	var token struct{ Token string }
	if err := json.NewDecoder(response.Body).Decode(&token); err != nil {
		return err
	}
	if token.Token == "" {
		return errors.New("Docker Hub returned an empty token")
	}
	endpoint := url.URL{Scheme: "https", Host: "registry-1.docker.io", Path: "/v2/" + repository + "/manifests/" + reference}
	request, err = http.NewRequestWithContext(r.ctx, http.MethodHead, endpoint.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token.Token)
	request.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
	manifest, err := client.Do(request)
	if err != nil {
		return err
	}
	defer manifest.Body.Close()
	if manifest.StatusCode != http.StatusOK {
		return fmt.Errorf("Docker Hub manifest request returned %s", manifest.Status)
	}
	return nil
}

func (r sandboxRunner) install() error {
	r.stage("Checking tools and target namespace")
	if err := checkSandboxTestOverrides(r.profile.CoreValues); err != nil {
		return err
	}
	version, err := r.helmCommand("version", "--template", "{{.Version}}").Output()
	if err != nil {
		return fmt.Errorf("read Helm version: %w", err)
	}
	if !strings.HasPrefix(string(version), "v3.") {
		return errors.New("this development installer requires Helm 3")
	}
	// Creating the namespace is also an atomic claim on the installation target.
	existing, err := r.kube("get", "namespace", r.profile.Namespace, "--ignore-not-found", "-o", "name").Output()
	if err != nil {
		return fmt.Errorf("check sandbox namespace: %w", err)
	}
	if strings.TrimSpace(string(existing)) != "" {
		return errors.New("sandbox namespace already exists; choose a fresh namespace")
	}
	serverVersion, err := r.serverVersion()
	if err != nil {
		return fmt.Errorf("read Kubernetes version: %w", err)
	}
	fmt.Fprintf(r.output, "Target Kubernetes %s. Upstream tested this chart on Kubernetes 1.33.\n", serverVersion)
	r.stage("Rendering charts and checking cluster readiness")
	plans, err := r.plan(serverVersion)
	if err != nil {
		return err
	}
	if err := r.checkReadiness(plans); err != nil {
		return err
	}
	r.stage("Checking container images")
	if err := r.verifyImages(plans); err != nil {
		return err
	}
	r.stage("Creating the sandbox namespace")
	if err := r.report("Creating sandbox namespace", r.kube("create", "namespace", r.profile.Namespace)); err != nil {
		return err
	}
	for _, chart := range r.charts() {
		r.stage("Installing " + chart.release + " and waiting for readiness")
		args := append([]string{"install", chart.release}, r.chartArgs(chart)...)
		args = append(args, "--wait", "--wait-for-jobs", "--timeout", "15m", "--hide-notes")
		if err := r.report("Installing "+chart.release+" and waiting for readiness", r.helmCommand(args...)); err != nil {
			return errors.Join(err, r.status())
		}
	}
	return r.validateInstalledSandbox()
}

func (r sandboxRunner) validateInstalledSandbox() error {
	r.stage("Checking backend and switch rollouts")
	data, err := r.helmCommand("list", "--all", "-o", "json").Output()
	if err != nil {
		return fmt.Errorf("read installed releases: %w", err)
	}
	var releases []struct{ Name, Status, Chart string }
	if err := json.Unmarshal(data, &releases); err != nil {
		return err
	}
	deployed := map[string]bool{}
	for _, release := range releases {
		for _, chart := range r.charts() {
			if release.Name == chart.release && release.Chart == chart.name+"-"+mojaloopVersion && release.Status == "deployed" {
				deployed[release.Name] = true
			}
		}
	}
	for _, chart := range r.charts() {
		if !deployed[chart.release] {
			return fmt.Errorf("%s %s must be deployed before running sandbox tests", chart.release, mojaloopVersion)
		}
		if err := r.report("Checking rollouts for "+chart.release, r.kube("rollout", "status", "deployment,statefulset", "-l", "app.kubernetes.io/instance="+chart.release, "--timeout=15s")); err != nil {
			return errors.Join(err, r.status())
		}
	}
	before, err := r.coreTestResults()
	if err != nil {
		return fmt.Errorf("read recorded test hooks: %w", err)
	}
	for i, name := range sandboxTests {
		phase, ok := before[name]
		if !ok {
			return fmt.Errorf("installed release is missing test hook %s", name)
		}
		if phase == "Succeeded" {
			fmt.Fprintf(r.output, "%s already succeeded according to Helm.\n", name)
			continue
		}
		if phase != "" {
			return fmt.Errorf("test %s has an existing %s run; inspect the hook before deliberately repeating it", name, phase)
		}
		r.stage([]string{"Running Mojaloop provisioning", "Running the golden-path payment test"}[i])
		if err := r.report("Running "+name, r.helmCommand("test", "mojaloop", "--filter", "name="+name, "--timeout", "10m", "--hide-notes")); err != nil {
			return errors.Join(err, r.status())
		}
		after, err := r.coreTestResults()
		if err != nil {
			return fmt.Errorf("read test result for %s: %w", name, err)
		}
		if after[name] != "Succeeded" {
			return fmt.Errorf("Helm did not record success for %s (phase %q)", name, after[name])
		}
	}
	fmt.Fprintln(r.output, "Backend, core, provisioning, and golden-path validation succeeded.")
	return nil
}

func checkSandboxTestOverrides(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read core values: %w", err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return errors.New("core values contain invalid YAML")
	}
	for _, key := range []string{"ml-ttk-test-setup", "ml-ttk-test-val-gp"} {
		if _, overridden := values[key]; overridden {
			return fmt.Errorf("installation requires the upstream %s test configuration", key)
		}
	}
	return nil
}

func (r sandboxRunner) checkInstallPermissions(plans []sandboxPlan) error {
	resources := map[string]bool{"secrets": true}
	for _, plan := range plans {
		for _, object := range plan.Objects {
			resource := strings.ToLower(object.Kind)
			if group, _, ok := strings.Cut(object.API, "/"); ok {
				resource += "." + group
			}
			resources[resource] = true
		}
	}
	names := make([]string, 0, len(resources))
	for resource := range resources {
		names = append(names, resource)
	}
	sort.Strings(names)
	for _, resource := range names {
		data, err := r.kube("auth", "can-i", "create", resource).Output()
		if err != nil || strings.TrimSpace(string(data)) != "yes" {
			return fmt.Errorf("cannot verify create permission for %s in %s", resource, r.profile.Namespace)
		}
	}
	fmt.Fprintln(r.output, "Creation permissions verified for rendered resource kinds.")
	return nil
}

func (r sandboxRunner) checkStorage(plans []sandboxPlan) error {
	data, err := r.kube("get", "storageclass", "-o", "json").Output()
	if err != nil {
		return fmt.Errorf("read storage classes: %w", err)
	}
	var classes struct {
		Items []struct {
			Metadata struct {
				Name        string
				Annotations map[string]string
			}
		}
	}
	if err := json.Unmarshal(data, &classes); err != nil {
		return err
	}
	available := map[string]bool{}
	defaults := 0
	for _, class := range classes.Items {
		available[class.Metadata.Name] = true
		if class.Metadata.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
			defaults++
		}
	}
	for _, plan := range plans {
		for _, object := range plan.Objects {
			for _, claim := range object.Claims {
				if claim.Class == nil && defaults != 1 {
					return fmt.Errorf("claim %s requires one default storage class", claim.Name)
				}
				if claim.Class != nil && !available[*claim.Class] {
					return fmt.Errorf("claim %s needs an available storage class; requested %q", claim.Name, *claim.Class)
				}
			}
		}
	}
	fmt.Fprintln(r.output, "Rendered claims reference available storage classes.")
	return nil
}

func (r sandboxRunner) checkSchedulableNode() error {
	data, err := r.kube("get", "nodes", "-o", "json").Output()
	if err != nil {
		return fmt.Errorf("read nodes: %w", err)
	}
	var nodes struct {
		Items []struct {
			Spec struct {
				Unschedulable bool
			}
			Status struct {
				NodeInfo struct {
					OperatingSystem string
				}
				Conditions []struct{ Type, Status string }
			}
		}
	}
	if err := json.Unmarshal(data, &nodes); err != nil {
		return err
	}
	for _, node := range nodes.Items {
		if node.Spec.Unschedulable || node.Status.NodeInfo.OperatingSystem != "linux" {
			continue
		}
		conditions := map[string]string{}
		for _, condition := range node.Status.Conditions {
			conditions[condition.Type] = condition.Status
		}
		if conditions["Ready"] == "True" && conditions["MemoryPressure"] == "False" &&
			conditions["DiskPressure"] == "False" && conditions["PIDPressure"] == "False" {
			return nil
		}
	}
	return errors.New("no uncordoned Linux node reports Ready with memory, disk, and PID pressure cleared")
}
