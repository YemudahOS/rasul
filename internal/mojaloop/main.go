package mojaloop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func Main() {
	mode := flag.String("mode", "dashboard", "dashboard or mojaloop (single Helm deployment)")
	role := flag.String("role", "", "dashboard role (hub or dfsp); omit to use startup selection")
	listen := flag.String("listen", "127.0.0.1:9080", "loopback dashboard address")
	publicURL := flag.String("public-url", "", "HTTPS dashboard URL served by a local reverse proxy")
	toolkitURL := flag.String("toolkit-url", "", "HTTPS Testing Toolkit URL served by a separate protected route")
	mcmURL := flag.String("mcm-url", "", "HTTPS Connection Manager URL served by a separate protected route")
	mcmValues := flag.String("mcm-values", "", "server-local Helm values for installing Connection Manager (default $HOME/mcm-values.yaml)")
	namespace := flag.String("hub-namespace", "mojaloop", "namespace of the Hub and backend")
	switchRelease := flag.String("switch-release", "switch", "Hub Helm release name")
	backendRelease := flag.String("backend-release", "backend", "example backend Helm release name")
	options := registerMojaloopFlags(flag.CommandLine)
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var err error
	switch *mode {
	case "mojaloop":
		err = options.deploy(ctx)
	case "dashboard":
		oidcConfig := keycloakConfig{issuer: os.Getenv("RASUL_KEYCLOAK_ISSUER"), clientID: os.Getenv("RASUL_KEYCLOAK_CLIENT_ID"), secret: os.Getenv("RASUL_KEYCLOAK_CLIENT_SECRET"), role: os.Getenv("RASUL_KEYCLOAK_ROLE")}
		err = serveDashboard(ctx, *listen, *namespace, *switchRelease, *backendRelease, *options, os.Getenv("RASUL_PASSWORD"), *publicURL, *toolkitURL, *mcmURL, *mcmValues, *role, oidcConfig)
	default:
		err = fmt.Errorf("unknown mode %q", *mode)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func serveDashboard(ctx context.Context, listen, namespace, switchRelease, backendRelease string, o mojaloopOptions, password, publicURL, toolkitURL, mcmURL, mcmValues, requestedRole string, oidcConfig keycloakConfig) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("-listen must be a loopback IP and port, such as 127.0.0.1:9080")
	}
	proxy, err := parsePublicOrigin(publicURL)
	if err != nil {
		return err
	}
	keycloak, err := newKeycloak(ctx, oidcConfig, proxy, &http.Client{Timeout: 10 * time.Second})
	if err != nil {
		return err
	}
	if keycloak == nil && len(password) < 16 {
		return errors.New("set RASUL_PASSWORD to a password of at least 16 characters")
	}
	toolkit, err := parsePublicOrigin(toolkitURL)
	if err != nil {
		return errors.New("-toolkit-url must be a dedicated HTTPS origin, such as https://toolkit.example.com")
	}
	if toolkit.host != "" && toolkit.host == proxy.host {
		return errors.New("-toolkit-url must use a separate HTTPS origin from the AMDTK dashboard")
	}
	mcm, err := parsePublicOrigin(mcmURL)
	if err != nil || (mcm.host != "" && (mcm.host == proxy.host || mcm.host == toolkit.host)) {
		return errors.New("-mcm-url must use a separate HTTPS origin, such as https://mcm.example.com")
	}
	if !dnsLabel(namespace, 63) || !dnsLabel(switchRelease, 38) || !dnsLabel(backendRelease, 53) || switchRelease == backendRelease {
		return errors.New("provide valid, distinct release names and a valid Hub namespace")
	}
	if o.timeout <= 0 || o.timeout > time.Hour {
		return errors.New("provide a positive -helm-timeout of up to 1h")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	hubOptions := toolkitURL != "" || mcmURL != "" || mcmValues != "" || namespace != "mojaloop" || switchRelease != "switch" || backendRelease != "backend"
	if mcmValues == "" {
		mcmValues = filepath.Join(home, "mcm-values.yaml")
	}
	managedConfig := filepath.Join(home, ".kube", "rasul-k3s.yaml")
	if o.kubeconfig == "" {
		o.kubeconfig = managedConfig
	}
	kubeconfig, err := filepath.Abs(o.kubeconfig)
	if err != nil {
		return err
	}
	if strings.TrimSpace(o.kubeContext) == "" {
		if kubeconfig != managedConfig && kubeconfig != k3sAdminConfig {
			return errors.New("provide -kube-context for a custom kubeconfig")
		}
		o.kubeContext = "default"
	}
	target := cluster{
		kubeconfig: kubeconfig, context: o.kubeContext, namespace: namespace,
		switchRelease: switchRelease, backendRelease: backendRelease, toolkitURL: toolkit.url, timeout: o.timeout, run: runCommand,
	}
	dashboard := newDashboard(ctx, target, password)
	defer dashboard.forwards.close()
	defer dashboard.dfspForwards.close()
	dashboard.publicOrigin = proxy
	dashboard.keycloak = keycloak
	dashboard.roleFile = filepath.Join(home, ".config", "rasul", "dashboard-role.json")
	hubOptions = hubOptions || (kubeconfig != managedConfig && kubeconfig != k3sAdminConfig)
	dashboard.role, err = dashboardRole(dashboard.roleFile, requestedRole, hubOptions)
	if err != nil {
		return err
	}
	if dashboard.role == "" && existingHubDashboard(ctx, target) {
		dashboard.role = roleHub
	}
	local := target
	local.kubeconfig, local.context = managedConfig, "default"
	dashboard.dfsp = local
	dashboard.dfspBootstrap, dashboard.dfspSetupUnavailable = newUbuntuSetup(local, managedConfig)
	if dashboard.role != roleDFSP {
		dashboard.environmentFile = environmentPath(home, target)
		dashboard.vaultFile = strings.TrimSuffix(dashboard.environmentFile, ".json") + "-vault.json"
		dashboard.vaultSettings, err = readVaultSettings(dashboard.vaultFile)
		if err != nil {
			return fmt.Errorf("read Vault settings: %w", err)
		}
		saved, err := readEnvironment(dashboard.environmentFile)
		if err != nil {
			return fmt.Errorf("read environment settings: %w", err)
		}
		if toolkitURL != "" {
			saved.ToolkitURL = toolkit.url
		}
		if mcmURL != "" {
			saved.MCMURL = mcm.url
		}
		dashboard.savedEnvironment, err = validateEnvironment(saved, proxy)
		if err != nil {
			return err
		}
		dashboard.mcmURL, dashboard.mcmValues = mcm.url, mcmValues
		dashboard.bootstrap, dashboard.setupUnavailable = newUbuntuSetup(target, managedConfig)
		if dashboard.role == roleHub && saved.KeepForward {
			dashboard.forwards.set("toolkit", "start")
		}
	}
	monitoring := dashboard.monitoringAccess()
	if dashboard.role != "" && (monitoring.KeepForward || monitoring.URL != "") {
		dashboard.activeForwards().set("grafana", "start")
	}
	server := &http.Server{
		Addr: listen, Handler: dashboard.routes(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	log.Printf("AMDTK dashboard listening on http://%s", listen)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func dnsLabel(value string, maxLength int) bool {
	return len(value) <= maxLength && helmName.MatchString(value)
}
