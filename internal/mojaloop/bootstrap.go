package mojaloop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	k3sVersion      = "v1.29.15+k3s1"
	helmVersion     = "v3.17.4"
	k3sAdminConfig  = "/etc/rancher/k3s/k3s.yaml"
	k3sInstaller    = "https://raw.githubusercontent.com/k3s-io/k3s/v1.29.15%2Bk3s1/install.sh"
	k3sInstallerSHA = "3ce239d57d43b2d836d2b561043433e6decae8b9dc41f5d13908c0fafb0340cd"
)

var helmSHA = map[string]string{
	"amd64": "c91e3d7293849eff3b4dc4ea7994c338bcc92f914864d38b5789bab18a1d775d",
	"arm64": "460a31d1511abb5ad776a26a2a3f0f1382a241b2df3c6d725b0f63c9058ba15a",
}

type ubuntuSetup struct {
	cluster
	adminConfig string
	arch        string
	root        bool
	find        func(string) (string, error)
}

func newUbuntuSetup(c cluster, managedConfig string) (*ubuntuSetup, string) {
	if runtime.GOOS != "linux" || helmSHA[runtime.GOARCH] == "" {
		return nil, "Run Rasul on an Ubuntu amd64 or arm64 server to install K3s and Helm."
	}
	distro, _ := os.ReadFile("/etc/os-release")
	isUbuntu := false
	for _, line := range strings.Split(string(distro), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		if key == "ID" && strings.Trim(value, "\"'") == "ubuntu" {
			isUbuntu = true
			break
		}
	}
	if !isUbuntu {
		return nil, "Run Rasul on Ubuntu to install K3s and Helm."
	}
	if c.context != "default" || (c.kubeconfig != managedConfig && c.kubeconfig != k3sAdminConfig) {
		return nil, "Start Rasul with its default local K3s configuration to use server setup."
	}
	if c.kubeconfig == k3sAdminConfig && os.Geteuid() != 0 {
		return nil, "Use Rasul's default kubeconfig to set up K3s as a non-root operator."
	}
	return &ubuntuSetup{cluster: c, adminConfig: k3sAdminConfig, arch: runtime.GOARCH, root: os.Geteuid() == 0, find: findTool}, ""
}

func (b ubuntuSetup) apply(ctx context.Context, progress func(string)) error {
	if err := b.prepareCluster(ctx, progress, true); err != nil {
		return err
	}
	for _, stage := range []struct{ label, component string }{
		{"Example backend", "example-backend"},
		{"Hub and Testing Toolkit", "core"},
	} {
		if err := b.setup(ctx, deploymentRequest{Component: stage.component}, func(message string) {
			progress(stage.label + " · " + message)
		}); err != nil {
			return fmt.Errorf("%s: %w", stage.label, err)
		}
	}
	if err := b.setupFinance(ctx, progress); err != nil {
		return err
	}
	progress("Mojaloop setup complete. Open Testing Toolkit or Finance Portal from Browser access.")
	return nil
}

func (b ubuntuSetup) prepareCluster(ctx context.Context, progress func(string), withHelm bool) error {
	progress("Checking Kubernetes on the Ubuntu server")
	_, k3sErr := b.find("k3s")
	var helmErr error
	if withHelm {
		_, helmErr = b.find("helm")
	}
	if k3sErr != nil {
		if _, err := os.Lstat(b.kubeconfig); !errors.Is(err, os.ErrNotExist) {
			return errors.New("a kubeconfig already exists and K3s is missing; resolve the existing cluster configuration before installing K3s")
		}
		if _, err := os.Lstat(b.adminConfig); !errors.Is(err, os.ErrNotExist) {
			return errors.New("K3s configuration already exists but its executable is unavailable; restore the existing K3s installation first")
		}
	}
	dir, err := os.MkdirTemp("", "rasul-ubuntu-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if k3sErr != nil || helmErr != nil {
		_, curlErr := b.find("curl")
		_, certErr := os.Stat("/etc/ssl/certs/ca-certificates.crt")
		if curlErr != nil || certErr != nil {
			progress("Installing curl and CA certificates")
			if _, err := b.admin(ctx, "apt-get", "update"); err != nil {
				return fmt.Errorf("update Ubuntu package index: %w", err)
			}
			if _, err := b.admin(ctx, "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "curl", "ca-certificates"); err != nil {
				return fmt.Errorf("install Ubuntu prerequisites: %w", err)
			}
		}
	}
	if k3sErr != nil {
		progress("Installing K3s " + k3sVersion)
		script := filepath.Join(dir, "install-k3s.sh")
		if err := b.download(ctx, k3sInstaller, script, k3sInstallerSHA); err != nil {
			return fmt.Errorf("download K3s installer: %w", err)
		}
		if _, err := b.admin(ctx, "env", "-i", "HOME=/root", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"INSTALL_K3S_VERSION="+k3sVersion, "sh", script, "server"); err != nil {
			return fmt.Errorf("install K3s: %w", err)
		}
	} else if _, err := b.run(ctx, nil, "systemctl", "is-active", "--quiet", "k3s"); err != nil {
		progress("Starting the existing K3s server")
		if _, err := b.admin(ctx, "systemctl", "start", "k3s"); err != nil {
			return fmt.Errorf("start the existing K3s server: %w", err)
		}
	}

	if helmErr != nil {
		progress("Installing Helm " + helmVersion)
		if err := b.installHelm(ctx, dir); err != nil {
			return fmt.Errorf("install Helm: %w", err)
		}
	}
	progress("Preparing private Kubernetes access")
	if err := b.prepareAccess(ctx); err != nil {
		return fmt.Errorf("prepare cluster access: %w", err)
	}
	progress("Waiting for Kubernetes nodes to be ready")
	if err := b.waitForNodes(ctx); err != nil {
		return err
	}
	if !withHelm {
		return nil
	}
	progress("Checking Helm access to the cluster")
	check, done := context.WithTimeout(ctx, 20*time.Second)
	_, err = b.releases(check, "")
	done()
	if err != nil {
		return fmt.Errorf("check Helm access: %w", err)
	}
	return nil
}

func (b ubuntuSetup) admin(ctx context.Context, command string, args ...string) ([]byte, error) {
	if b.root {
		return b.run(ctx, nil, command, args...)
	}
	output, err := b.run(ctx, nil, "sudo", append([]string{"-n", "--", command}, args...)...)
	if err != nil && strings.Contains(err.Error(), "sudo:") {
		return nil, fmt.Errorf("Ubuntu setup needs root or sudo without a password prompt: %w", err)
	}
	return output, err
}

func (b ubuntuSetup) download(ctx context.Context, url, destination, wantSHA string) error {
	if _, err := b.run(ctx, nil, "curl", "-fsSL", "--proto", "=https", "--proto-redir", "=https",
		"--connect-timeout", "10", "--max-time", "180", "--max-filesize", "67108864", "--output", destination, url); err != nil {
		return err
	}
	return verifyDownload(destination, wantSHA)
}

func verifyDownload(destination, wantSHA string) error {
	file, err := os.Open(destination)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != wantSHA {
		return errors.New("download checksum mismatch")
	}
	return nil
}

func (b ubuntuSetup) installHelm(ctx context.Context, dir string) error {
	file := "helm-" + helmVersion + "-linux-" + b.arch + ".tar.gz"
	archive := filepath.Join(dir, file)
	if err := b.download(ctx, "https://get.helm.sh/"+file, archive, helmSHA[b.arch]); err != nil {
		return err
	}
	member := "linux-" + b.arch + "/helm"
	if _, err := b.run(ctx, nil, "tar", "-xzf", archive, "-C", dir, member); err != nil {
		return err
	}
	_, err := b.admin(ctx, "install", "-m", "755", filepath.Join(dir, member), "/usr/local/bin/helm")
	return err
}

func (b ubuntuSetup) prepareAccess(ctx context.Context) error {
	admin, err := os.ReadFile(b.adminConfig)
	if err != nil && b.kubeconfig != b.adminConfig {
		admin, err = b.admin(ctx, "cat", b.adminConfig)
	}
	if err != nil {
		return err
	}
	if b.kubeconfig == b.adminConfig {
		return nil
	}
	return writeKubeconfig(b.kubeconfig, admin)
}

func writeKubeconfig(path string, config []byte) error {
	if len(bytes.TrimSpace(config)) == 0 {
		return errors.New("the K3s admin kubeconfig is empty")
	}
	existing, err := os.ReadFile(path)
	switch {
	case err == nil:
		if !bytes.Equal(config, existing) {
			return fmt.Errorf("%s differs from the local K3s admin kubeconfig; inspect it or start Rasul with the K3s admin path", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("restrict %s to its owner before using it", path)
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".rasul-k3s-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(config)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), path)
}

func (b ubuntuSetup) waitForNodes(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		_, err := b.kubectl(ctx, nil, "wait", "--for=condition=Ready", "nodes", "--all", "--timeout=15s")
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for Kubernetes nodes: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

func (d *dashboard) setupStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"available": d.bootstrap != nil,
		"reason":    d.setupUnavailable,
	})
}

func (d *dashboard) setupServer(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server setup request"})
		return
	}
	if d.bootstrap == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": d.setupUnavailable})
		return
	}
	bootstrap := *d.bootstrap
	bootstrap.cluster = d.configuredCluster()
	d.startOperation(w, "setup", "", "Starting Ubuntu setup", bootstrap.apply)
}
