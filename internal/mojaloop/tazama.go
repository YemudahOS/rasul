package mojaloop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const tazamaVersion = "4.0.0"
const tazamaRevision = "e26170d62ffa824a3561c0dd003e7bf3ee4dc260"
const tazamaArchiveSHA = "f9a3ee4c78c53c8bbc6ca21cceb4b18c9bbe02591effb0426eaebeece7d0d4b1"
const tazamaHelmfile = "1.8.6"
const tazamaHelmfileSHA = "2018c1c2a9a5f113f298565ad65199bde2a9c8f9b417a5237d998e55a8fd157b"
const tazamaRoleLabel = "rasul.mojaloop.io/tazama-role"

type tazamaInstall struct {
	Extensions bool `json:"extensions"`
	Analytics  bool `json:"analytics"`
}

type tazamaProfile struct {
	cluster
	role      string
	namespace string
	dir       string
}

func (d *dashboard) tazamaProfile() tazamaProfile {
	role := d.currentRole()
	target := d.cluster
	if role == roleDFSP {
		target = d.dfsp
	}
	profile := tazamaProfile{cluster: target, role: role, namespace: "tazama-" + role}
	if d.roleFile != "" {
		key := sha256.Sum256([]byte(target.kubeconfig + "\x00" + target.context))
		profile.dir = filepath.Join(filepath.Dir(d.roleFile), fmt.Sprintf("tazama-%s-%x", role, key[:8]))
	}
	return profile
}

func (d *dashboard) registerTazamaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tazama", d.tazamaStatus)
	mux.HandleFunc("POST /api/tazama/install", d.installTazama)
	mux.HandleFunc("POST /api/tazama/test", d.testTazama)
}

func (p tazamaProfile) installedNamespace(ctx context.Context) (bool, error) {
	raw, err := p.kubectl(ctx, nil, "get", "namespace", p.namespace, "--ignore-not-found", "-o", "json")
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false, err
	}
	var ns struct {
		Metadata struct{ Labels map[string]string }
		Status   struct{ Phase string }
	}
	if err := json.Unmarshal(raw, &ns); err != nil {
		return false, err
	}
	if ns.Metadata.Labels[tazamaRoleLabel] != p.role || ns.Status.Phase != "Active" {
		return false, fmt.Errorf("namespace %s already exists and is not an active Rasul Tazama namespace", p.namespace)
	}
	return true, nil
}

func (p tazamaProfile) ensureTazamaNamespace(ctx context.Context) error {
	exists, err := p.installedNamespace(ctx)
	if err != nil || exists {
		return err
	}
	manifest := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: %s\n", p.namespace, tazamaRoleLabel, p.role)
	_, err = p.kubectl(ctx, []byte(manifest), "create", "-f", "-")
	return err
}

func (d *dashboard) tazamaStatus(w http.ResponseWriter, r *http.Request) {
	p := d.tazamaProfile()
	result := struct {
		State           string `json:"state"`
		Namespace       string `json:"namespace"`
		Version         string `json:"version"`
		CanInstall      bool   `json:"canInstall"`
		CoreInstalled   bool   `json:"coreInstalled"`
		Extensions      bool   `json:"extensions"`
		Analytics       bool   `json:"analytics"`
		PackagesPending bool   `json:"packagesPending"`
	}{State: "missing", Namespace: p.namespace, Version: tazamaVersion,
		CanInstall: runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && p.dir != ""}
	if p.role == roleDFSP && d.dfspBootstrap == nil {
		result.CanInstall = false
	}
	// Fresh Ubuntu installs can start before a kubeconfig is generated.
	if _, err := os.Stat(p.kubeconfig); p.kubeconfig == "" || errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, result)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	exists, err := p.installedNamespace(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not check the role's Tazama namespace: " + err.Error()})
		return
	}
	if exists {
		result.State = "not ready"
		if p.tazamaHealthy(ctx) {
			result.State = "ready"
		}
		if p.dir != "" {
			desired, desiredErr := readTazamaPackages(filepath.Join(p.dir, "packages.json"))
			applied, appliedErr := readTazamaPackages(filepath.Join(p.dir, "applied-packages.json"))
			result.CoreInstalled = appliedErr == nil
			result.Extensions, result.Analytics = applied.Extensions, applied.Analytics
			result.PackagesPending = desiredErr != nil || appliedErr != nil || desired != applied
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (p tazamaProfile) tazamaHealthy(ctx context.Context) bool {
	raw, err := p.kubectl(ctx, nil, "get", "--raw", "/api/v1/namespaces/"+p.namespace+"/services/http:tms-service:3000/proxy/health")
	var health struct{ Status string }
	return err == nil && json.Unmarshal(raw, &health) == nil && strings.EqualFold(health.Status, "up")
}

func (d *dashboard) installTazama(w http.ResponseWriter, r *http.Request) {
	var req tazamaInstall
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Tazama installation request"})
		return
	}
	p := d.tazamaProfile()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || p.dir == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "install Tazama from an Ubuntu amd64 Rasul server"})
		return
	}
	d.startOperation(w, "tazama", "", "Starting Tazama setup", func(ctx context.Context, progress func(string)) error {
		bootstrap := d.bootstrap
		if p.role == roleDFSP {
			bootstrap = d.dfspBootstrap
			if bootstrap == nil {
				return errors.New("Tazama requires the local DFSP Ubuntu deployment profile")
			}
		}
		if _, err := os.Stat(p.kubeconfig); errors.Is(err, os.ErrNotExist) && bootstrap != nil {
			if err := bootstrap.prepareCluster(ctx, progress, true); err != nil {
				return err
			}
		} else if _, err := findTool("helm"); err != nil && bootstrap != nil {
			if err := bootstrap.prepareCluster(ctx, progress, true); err != nil {
				return err
			}
		}
		return p.deployTazama(ctx, req, progress)
	})
}

func (p tazamaProfile) deployTazama(ctx context.Context, options tazamaInstall, progress func(string)) error {
	// Optional packages are additive. A failed attempt keeps the desired
	// package set so a retry cannot remove a partially installed release.
	path := filepath.Join(p.dir, "packages.json")
	saved, err := readTazamaPackages(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read Tazama package settings: %w", err)
	}
	options.Extensions = options.Extensions || saved.Extensions || options.Analytics
	options.Analytics = options.Analytics || saved.Analytics
	progress("Preparing the role's private Tazama namespace")
	if err := p.ensureTazamaNamespace(ctx); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(p.dir, "secrets.json")); errors.Is(err, os.ErrNotExist) {
		resources, err := p.kubectl(ctx, nil, "-n", p.namespace, "get", "pvc,secret", "-o", "name")
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(resources)) != 0 {
			return errors.New("restore this Tazama installation's secrets.json before retrying")
		}
	}
	progress("Preparing the pinned Tazama installer and Helmfile")
	stack, helmfile, err := p.prepareTazamaTools(ctx)
	if err != nil {
		return err
	}
	if err := writeSettings(path, options); err != nil {
		return err
	}
	rules := filepath.Join(p.dir, "rules.yaml")
	if err := writeSettings(rules, map[string]any{"rules": map[string][]string{"enabled": {"901", "902"}}}); err != nil {
		return err
	}
	helm, err := findTool("helm")
	if err != nil {
		return fmt.Errorf("find Helm: %w", err)
	}
	progress("Deploying authenticated Tazama " + tazamaVersion + " Core and selected packages")
	args := p.tazamaArgs(helmfile, helm, stack, options)
	// Helmfile can include rendered values in errors. Kubernetes readiness is
	// reported separately so credentials never enter dashboard operation logs.
	if _, err := p.run(ctx, nil, "env", args...); err != nil {
		if status, statusErr := p.kubectl(ctx, nil, "-n", p.namespace, "get", "pods,jobs", "--no-headers"); statusErr == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(status)), "\n") {
				if line != "" {
					progress(line)
				}
			}
		}
		return errors.New("Tazama Helmfile sync failed; inspect the Helm releases and pod events in " + p.namespace)
	}
	progress("Checking the Tazama transaction monitoring API")
	ready, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for !p.tazamaHealthy(ready) {
		select {
		case <-ready.Done():
			return errors.New("Tazama installed but its transaction monitoring API is not healthy")
		case <-time.After(3 * time.Second):
		}
	}
	if err := writeSettings(filepath.Join(p.dir, "applied-packages.json"), options); err != nil {
		return err
	}
	progress("Tazama transaction monitoring API is ready")
	return nil
}

func readTazamaPackages(path string) (tazamaInstall, error) {
	var options tazamaInstall
	raw, err := os.ReadFile(path)
	if err != nil {
		return options, err
	}
	err = json.Unmarshal(raw, &options)
	return options, err
}

func (p tazamaProfile) tazamaArgs(helmfile, helm, stack string, options tazamaInstall) []string {
	args := []string{"TAZAMA_CLOUD=onprem", "TAZAMA_SIZING=standard", helmfile, "--kubeconfig", p.kubeconfig,
		"--helm-binary", helm,
		"--kube-context", p.context, "--file", filepath.Join(stack, "helmfile.yaml.gotmpl"), "--environment", "core",
		"--state-values-set-string", "namespace=" + p.namespace,
		"--state-values-set-string", "global.tazamaVersion=" + tazamaVersion,
		"--state-values-file", filepath.Join(p.dir, "rules.yaml"),
		"--state-values-set", "auth.authenticated=true,auth.emptyRealm=true,ingress.enabled=false"}
	if options.Extensions {
		args = append(args, "--state-values-set", "install.connectionStudio=true,install.ruleStudio=true,install.cms=true,install.dems=true,install.deapi=true,install.opensearch=true,install.couchdb=true,install.flowable=true,install.sftp=true")
	}
	if options.Analytics {
		args = append(args, "--state-values-set", "install.biar=true,install.postgresqlReplica=true")
	}
	return append(args, "sync")
}

func (p tazamaProfile) prepareTazamaTools(ctx context.Context) (stack, helmfile string, err error) {
	if err := os.MkdirAll(p.dir, 0700); err != nil {
		return "", "", err
	}
	work, err := os.MkdirTemp(p.dir, ".install-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(work)
	downloader := ubuntuSetup{cluster: p.cluster}
	stack = filepath.Join(p.dir, "tazama-helm-"+tazamaRevision)
	if _, err := os.Stat(filepath.Join(stack, "helmfile.yaml.gotmpl")); errors.Is(err, os.ErrNotExist) {
		archive := filepath.Join(work, "charts.tar.gz")
		if err := downloader.download(ctx, "https://codeload.github.com/tazama-lf/tazama-helm/tar.gz/"+tazamaRevision, archive, tazamaArchiveSHA); err != nil {
			return "", "", fmt.Errorf("download Tazama charts: %w", err)
		}
		if _, err := p.run(ctx, nil, "tar", "-xzf", archive, "-C", work); err != nil {
			return "", "", err
		}
		if err := os.Rename(filepath.Join(work, filepath.Base(stack)), stack); err != nil {
			return "", "", err
		}
	} else if err != nil {
		return "", "", err
	}
	// Preserve the SQL dollar delimiters in the upstream replication init script.
	datastore := filepath.Join(stack, "datastore", "helmfile.yaml.gotmpl")
	raw, err := os.ReadFile(datastore)
	if err != nil {
		return "", "", err
	}
	if bytes.Contains(raw, []byte("<<-EOSQL")) {
		patched := bytes.ReplaceAll(raw, []byte("<<-EOSQL"), []byte("<<-'EOSQL'"))
		if err := os.WriteFile(datastore, patched, 0600); err != nil {
			return "", "", err
		}
	}
	helmfile = filepath.Join(p.dir, "helmfile-"+tazamaHelmfile)
	if _, err := os.Stat(helmfile); errors.Is(err, os.ErrNotExist) {
		archive := filepath.Join(work, "helmfile.tar.gz")
		url := "https://github.com/helmfile/helmfile/releases/download/v" + tazamaHelmfile + "/helmfile_" + tazamaHelmfile + "_linux_amd64.tar.gz"
		if err := downloader.download(ctx, url, archive, tazamaHelmfileSHA); err != nil {
			return "", "", fmt.Errorf("download Helmfile: %w", err)
		}
		if _, err := p.run(ctx, nil, "tar", "-xzf", archive, "-C", work, "helmfile"); err != nil {
			return "", "", err
		}
		if err := os.Rename(filepath.Join(work, "helmfile"), helmfile); err != nil {
			return "", "", err
		}
	} else if err != nil {
		return "", "", err
	}
	secrets := filepath.Join(p.dir, "secrets.json")
	if err := prepareTazamaSecrets(secrets); err != nil {
		return "", "", err
	}
	stackSecrets := filepath.Join(stack, "values", "secrets.yaml")
	if _, err := os.Lstat(stackSecrets); errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink(secrets, stackSecrets); err != nil {
			return "", "", err
		}
	} else if err != nil {
		return "", "", err
	}
	return stack, helmfile, nil
}

func prepareTazamaSecrets(path string) error {
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	secret := func() string {
		var random [24]byte
		rand.Read(random[:])
		return base64.RawURLEncoding.EncodeToString(random[:])
	}
	settings := map[string]any{"secrets": map[string]any{
		"postgres": map[string]string{"username": "postgres", "password": secret(), "replicationPassword": secret()},
		"keycloak": map[string]string{"adminUser": "admin", "adminPassword": secret(), "clientSecret": secret()},
		"valkey":   map[string]string{"password": secret()},
		"auth": map[string]string{
			"publicKey":  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})),
			"privateKey": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		},
		"dockerHub": map[string]any{"createPullSecret": false, "username": "", "password": "", "email": ""},
	}}
	return writeSettings(path, settings)
}
