package mojaloop

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const mojaloopRepo = "https://mojaloop.github.io/helm/repo/"

var (
	helmName     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	chartVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

type mojaloopOptions struct {
	component, version, release, namespace string
	kubeconfig, kubeContext, values        string
	timeout                                time.Duration
}

func registerMojaloopFlags(flags *flag.FlagSet) *mojaloopOptions {
	o := &mojaloopOptions{}
	flags.StringVar(&o.component, "mojaloop-component", "core", "Mojaloop chart to deploy: core, example-backend, or simulator")
	flags.StringVar(&o.version, "chart-version", "", "exact Mojaloop Helm chart version")
	flags.StringVar(&o.release, "helm-release", "", "Helm release name")
	flags.StringVar(&o.namespace, "namespace", "", "target Kubernetes namespace")
	flags.StringVar(&o.kubeconfig, "kubeconfig", "", "path to the Kubernetes configuration file")
	flags.StringVar(&o.kubeContext, "kube-context", "", "target Kubernetes context in kubeconfig")
	flags.StringVar(&o.values, "helm-values", "", "path to the chart values YAML file")
	flags.DurationVar(&o.timeout, "helm-timeout", 15*time.Minute, "Helm timeout for Kubernetes operations")
	return o
}

func (o mojaloopOptions) helmArgs() ([]string, error) {
	var chart string
	switch o.component {
	case "core":
		chart = "mojaloop"
	case "example-backend":
		chart = "example-mojaloop-backend"
	case "simulator":
		chart = simulatorChart
	default:
		return nil, fmt.Errorf("mojaloop-component must be core, example-backend, or simulator")
	}
	if !chartVersion.MatchString(o.version) {
		return nil, fmt.Errorf("chart-version must pin an exact version such as 1.2.3")
	}
	if len(o.release) > 53 || !helmName.MatchString(o.release) {
		return nil, fmt.Errorf("helm-release must be a lowercase DNS label of at most 53 characters")
	}
	if len(o.namespace) > 63 || !helmName.MatchString(o.namespace) {
		return nil, fmt.Errorf("namespace must be a lowercase DNS label of at most 63 characters")
	}
	if strings.TrimSpace(o.kubeContext) == "" || o.timeout <= 0 {
		return nil, fmt.Errorf("provide a kube-context and a positive helm-timeout")
	}
	kubeconfig, err := localMojaloopFile("kubeconfig", o.kubeconfig)
	if err != nil {
		return nil, err
	}
	values, err := localMojaloopFile("helm-values", o.values)
	if err != nil {
		return nil, err
	}
	return []string{
		"upgrade", "--install", o.release, chart,
		"--repo", mojaloopRepo, "--version", o.version,
		"--kubeconfig", kubeconfig, "--kube-context", o.kubeContext,
		"--namespace", o.namespace, "--create-namespace", "--values", values,
		"--wait", "--wait-for-jobs", "--timeout", o.timeout.String(),
	}, nil
}

func localMojaloopFile(flagName, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("provide -%s", flagName)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", flagName, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", flagName, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must point to a regular file", flagName)
	}
	return absolute, nil
}

func (o mojaloopOptions) deploy(ctx context.Context) error {
	args, err := o.helmArgs()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "helm", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("deploy Mojaloop Helm release %q: %w", o.release, err)
	}
	return nil
}
