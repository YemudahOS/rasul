package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const mojaloopVersion = "17.2.0"

type mojaloopProfile struct {
	Context       string `json:"context"`
	Namespace     string `json:"namespace"`
	BackendValues string `json:"backendValues"`
	CoreValues    string `json:"coreValues"`
}

type sandboxChart struct {
	name, release, values string
}

type sandboxObject struct {
	API      string `yaml:"apiVersion" json:"apiVersion"`
	Kind     string `yaml:"kind" json:"kind"`
	Metadata struct {
		Name        string            `yaml:"name" json:"name"`
		Namespace   string            `yaml:"namespace" json:"namespace,omitempty"`
		Annotations map[string]string `yaml:"annotations" json:"-"`
	} `yaml:"metadata" json:"metadata"`
	Spec struct {
		Type        string   `yaml:"type"`
		ExternalIPs []string `yaml:"externalIPs"`
	} `yaml:"spec" json:"-"`
	Hook     string           `yaml:"-" json:"hook,omitempty"`
	Workload *sandboxWorkload `yaml:"-" json:"workload,omitempty"`
	Claims   []sandboxClaim   `yaml:"-" json:"claims,omitempty"`
}

type sandboxContainer struct {
	Name      string `yaml:"name" json:"name"`
	Image     string `yaml:"image" json:"image"`
	Resources struct {
		Requests map[string]string `yaml:"requests" json:"requests,omitempty"`
		Limits   map[string]string `yaml:"limits" json:"limits,omitempty"`
	} `yaml:"resources" json:"resources"`
}

type sandboxPodSpec struct {
	Containers     []sandboxContainer `yaml:"containers" json:"containers"`
	InitContainers []sandboxContainer `yaml:"initContainers" json:"initContainers,omitempty"`
}

type sandboxWorkload struct {
	Replicas       *int `yaml:"replicas" json:"replicas,omitempty"`
	sandboxPodSpec `yaml:",inline"`
}

type sandboxClaim struct {
	Name    string  `json:"name"`
	Class   *string `json:"storageClass,omitempty"`
	Storage string  `json:"storage"`
}

type sandboxClaimSpec struct {
	StorageClass *string `yaml:"storageClassName"`
	Resources    struct {
		Requests map[string]string `yaml:"requests"`
	} `yaml:"resources"`
}

type sandboxPlan struct {
	Release string          `json:"release"`
	Objects []sandboxObject `json:"objects"`
	Images  []string        `json:"images"`
}

var sandboxName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func runMojaloop(ctx context.Context, args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected mojaloop plan, diff, check, images, install, validate, or status")
	}
	flags := flag.NewFlagSet("mojaloop "+args[0], flag.ContinueOnError)
	flags.SetOutput(output)
	path := flags.String("profile", "mojaloop.sandbox.example.json", "sandbox profile JSON")
	chartDir := flags.String("chart-dir", "", "directory containing local upstream chart archives")
	confirm := flags.String("confirm", "", "installation target, written as context/namespace")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	runner, err := loadSandboxRunner(ctx, *path, *chartDir, output)
	if err != nil {
		return err
	}
	profile := runner.profile
	switch args[0] {
	case "plan":
		plans, err := runner.plan("")
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(plans)
	case "check":
		return runner.checkProfile()
	case "diff":
		changes, err := runner.diff()
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(changes)
	case "images":
		plans, err := runner.plan("")
		if err != nil {
			return err
		}
		return runner.verifyImages(plans)
	case "install", "validate":
		if *confirm != profile.Context+"/"+profile.Namespace {
			return fmt.Errorf("%s requires -confirm CONTEXT/NAMESPACE matching the profile", args[0])
		}
		if args[0] == "validate" {
			return runner.validateInstalledSandbox()
		}
		return runner.install()
	case "status":
		return runner.status()
	default:
		return fmt.Errorf("unknown mojaloop command %q", args[0])
	}
}

func loadSandboxRunner(ctx context.Context, path, chartDir string, output io.Writer) (sandboxRunner, error) {
	runner := sandboxRunner{ctx: ctx, helm: os.Getenv("RASUL_HELM_BINARY"), chartDir: chartDir, output: output}
	if runner.helm == "" {
		runner.helm = "helm"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return runner, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	profile := &runner.profile
	if err := decoder.Decode(profile); err != nil {
		return runner, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return runner, errors.New("expected one profile object")
	}
	if strings.TrimSpace(profile.Context) == "" || !sandboxName.MatchString(profile.Namespace) ||
		profile.BackendValues == "" || profile.CoreValues == "" {
		return runner, errors.New("profile requires an explicit context, a DNS-label namespace, and both values files")
	}
	if !filepath.IsAbs(profile.BackendValues) {
		profile.BackendValues = filepath.Join(filepath.Dir(path), profile.BackendValues)
	}
	if !filepath.IsAbs(profile.CoreValues) {
		profile.CoreValues = filepath.Join(filepath.Dir(path), profile.CoreValues)
	}
	return runner, nil
}

type sandboxRunner struct {
	onStage        func(string)
	ctx            context.Context
	profile        mojaloopProfile
	helm, chartDir string
	output         io.Writer
}

func (r sandboxRunner) kube(args ...string) *exec.Cmd {
	return exec.CommandContext(r.ctx, "kubectl", append([]string{"--context=" + r.profile.Context, "--namespace=" + r.profile.Namespace, "--request-timeout=20s"}, args...)...)
}

func (r sandboxRunner) helmCommand(args ...string) *exec.Cmd {
	return exec.CommandContext(r.ctx, r.helm, append([]string{"--kube-context=" + r.profile.Context, "--namespace=" + r.profile.Namespace}, args...)...)
}

func decodeSandboxPlan(release string, data []byte) (sandboxPlan, error) {
	plan := sandboxPlan{Release: release}
	images := map[string]bool{}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		if err := decoder.Decode(&doc); err != nil {
			if err == io.EOF {
				break
			}
			return plan, errors.New("rendered chart contains invalid YAML")
		}
		var object sandboxObject
		if err := doc.Decode(&object); err != nil {
			return plan, errors.New("rendered chart contains invalid object metadata")
		}
		if object.Kind == "" {
			continue
		}
		object.Hook = object.Metadata.Annotations["helm.sh/hook"]
		if err := object.readWorkload(&doc); err != nil {
			return plan, fmt.Errorf("invalid workload or storage specification for %s %s", object.Kind, object.Metadata.Name)
		}
		plan.Objects = append(plan.Objects, object)
		collectSandboxImages(&doc, images)
	}
	for image := range images {
		plan.Images = append(plan.Images, image)
	}
	sort.Strings(plan.Images)
	return plan, nil
}

func (object *sandboxObject) readWorkload(doc *yaml.Node) error {
	var document struct {
		Spec struct {
			sandboxWorkload      `yaml:",inline"`
			sandboxClaimSpec     `yaml:",inline"`
			Template             struct{ Spec sandboxPodSpec } `yaml:"template"`
			VolumeClaimTemplates []struct {
				Metadata struct{ Name string }
				Spec     sandboxClaimSpec
			} `yaml:"volumeClaimTemplates"`
		}
	}
	switch object.Kind {
	case "Pod", "Job", "Deployment", "StatefulSet", "PersistentVolumeClaim":
	default:
		return nil
	}
	if err := doc.Decode(&document); err != nil {
		return err
	}
	spec := document.Spec
	if object.Kind == "PersistentVolumeClaim" {
		object.Claims = []sandboxClaim{{Name: object.Metadata.Name, Class: spec.StorageClass, Storage: spec.Resources.Requests["storage"]}}
		return nil
	}
	workload := spec.sandboxWorkload
	if object.Kind != "Pod" {
		workload.sandboxPodSpec = spec.Template.Spec
	}
	object.Workload = &workload
	for _, claim := range spec.VolumeClaimTemplates {
		object.Claims = append(object.Claims, sandboxClaim{Name: claim.Metadata.Name, Class: claim.Spec.StorageClass, Storage: claim.Spec.Resources.Requests["storage"]})
	}
	return nil
}

func collectSandboxImages(node *yaml.Node, images map[string]bool) {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			switch key.Value {
			case "containers", "initContainers", "ephemeralContainers":
				if value.Kind != yaml.SequenceNode {
					continue
				}
				for _, container := range value.Content {
					if container.Kind != yaml.MappingNode {
						continue
					}
					for j := 0; j+1 < len(container.Content); j += 2 {
						if container.Content[j].Value == "image" && container.Content[j+1].Kind == yaml.ScalarNode {
							images[container.Content[j+1].Value] = true
						}
					}
				}
			case "spec", "jobTemplate", "template":
				collectSandboxImages(value, images)
			}
		}
		return
	}
	if node.Kind == yaml.DocumentNode {
		for _, child := range node.Content {
			collectSandboxImages(child, images)
		}
	}
}
