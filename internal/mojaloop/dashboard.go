package mojaloop

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed web/*
var webFiles embed.FS

type operation struct {
	Component    string `json:"component"`
	DFSP         string `json:"dfsp,omitempty"`
	State        string `json:"state"`
	Message      string `json:"message"`
	Log          string `json:"log,omitempty"`
	LogTruncated bool   `json:"logTruncated,omitempty"`
}

type dashboard struct {
	context              context.Context
	cluster              cluster
	password             [32]byte
	keycloak             *keycloakAuth
	forwards             *forwardManager
	dfspForwards         *forwardManager
	publicOrigin         publicOrigin
	mcmURL               string
	mcmValues            string
	environmentFile      string
	savedEnvironment     environmentSettings
	vaultFile            string
	vaultSettings        vaultSettings
	bootstrap            *ubuntuSetup
	setupUnavailable     string
	roleFile             string
	role                 string
	dfsp                 cluster
	dfspBootstrap        *ubuntuSetup
	dfspSetupUnavailable string
	mu                   sync.Mutex
	latest               operation
	testingMu            sync.Mutex
	sessionMu            sync.Mutex
	operatorSessions     map[string]time.Time
}

func newDashboard(ctx context.Context, target cluster, password string) *dashboard {
	d := &dashboard{
		context: ctx, cluster: target, password: sha256.Sum256([]byte(password)), role: roleHub,
		forwards:         newForwardManager(ctx, target.runPortForward),
		operatorSessions: make(map[string]time.Time),
	}
	d.dfspForwards = newScopedForwardManager(ctx, func(ctx context.Context, f forwardTarget, ready func()) error {
		return d.dfsp.runPortForward(ctx, f, ready)
	}, []forwardTarget{{"grafana", dfspMonitoring.Namespace, dfspMonitoring.Grafana, "8300:80"}})
	return d
}

func (d *dashboard) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/deployments", d.inventory)
	mux.HandleFunc("GET /api/dfsps", d.dfspInventory)
	mux.HandleFunc("GET /api/operation", d.operation)
	d.registerMonitoringRoutes(mux)
	mux.HandleFunc("POST /api/deployments", d.deploy)
	mux.HandleFunc("POST /api/dfsps/remove", d.removeAdapter)
	mux.HandleFunc("POST /api/dfsps/certificates", d.dfspCertificates)
	mux.HandleFunc("POST /api/dfsps/real-adapter", d.connectRealAdapter)
	mux.HandleFunc("GET /api/dfsps/adapter-namespaces", d.listAdapterNamespaces)
	mux.HandleFunc("GET /api/dfsp-testing", d.dfspTestingInventory)
	mux.HandleFunc("GET /api/dfsp-testing/runs", d.dfspTestingRuns)
	mux.HandleFunc("POST /api/dfsp-testing", d.dfspTesting)
	mux.HandleFunc("POST /api/dfsp-testing/collections", d.exportTTKCollection)
	mux.HandleFunc("GET /api/forwards", d.forwardStatus)
	mux.HandleFunc("GET /api/browser-access", d.browserAccess)
	mux.HandleFunc("GET /api/hub/participants", d.hubParticipants)
	mux.HandleFunc("POST /api/finance/install", func(w http.ResponseWriter, r *http.Request) {
		var req struct{}
		if !decodeRequest(w, r, &req) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Finance Portal deployment request"})
			return
		}
		d.startOperation(w, "finance", "", "Starting Finance Portal deployment", d.cluster.setupFinance)
	})
	mux.HandleFunc("GET /finance/", d.financeWeb)
	mux.HandleFunc("GET /finance/ledger/", d.financeLedger)
	mux.HandleFunc("PUT /finance/ledger/", d.financeLedger)
	mux.HandleFunc("POST /finance/ledger/", d.financeLedger)
	for _, asset := range []string{"/config.json", "/remotes.json", "/runtime-env.js", "/images/"} {
		mux.HandleFunc("GET "+asset, d.financeWeb)
	}
	mux.HandleFunc("GET /api/browser-services", d.browserServices)
	mux.HandleFunc("POST /api/toolkit/configure", d.configureToolkit)
	mux.HandleFunc("POST /api/mcm/install", d.installMCM)
	mux.HandleFunc("POST /api/mcm/repair", d.repairMCM)
	mux.HandleFunc("POST /api/mcm/database", d.configureMCMDatabase)
	mux.HandleFunc("POST /api/forwards/{id}", d.changeForward)
	mux.HandleFunc("GET /api/setup", d.setupStatus)
	mux.HandleFunc("POST /api/setup", d.setupServer)
	mux.HandleFunc("GET /api/environment-setup", d.environmentConfig)
	mux.HandleFunc("POST /api/environment-setup", d.completeEnvironment)
	mux.HandleFunc("GET /api/vault/config", d.vaultConfiguration)
	mux.HandleFunc("POST /api/vault/health", d.vaultHealthCheck)
	mux.HandleFunc("POST /api/vault/install", d.installVault)
	mux.HandleFunc("POST /api/vault/setup-k3s", d.setupK3sVault)
	mux.HandleFunc("POST /api/vault/setup-mcm", d.configureK3sVaultMCM)
	mux.HandleFunc("POST /api/vault/initialize", d.initializeK3sVault)
	mux.HandleFunc("GET /api/vault/recovery", d.downloadK3sVaultInitialization)
	mux.HandleFunc("POST /api/vault/unseal", d.unsealK3sVault)
	mux.HandleFunc("POST /api/vault/prepare-k3s-tls", d.prepareVaultK3sTLS)
	mux.HandleFunc("POST /api/vault/connect", d.connectMCMVault)
	static, _ := fs.Sub(webFiles, "web")
	files := http.FileServerFS(static)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if financeShellAsset.MatchString(r.URL.Path) {
			d.financeWeb(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	startup, dfsp := d.startupRoutes(static), d.dfspRoutes(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		origin := d.requestOrigin(r)
		if origin == "" {
			http.Error(w, "open the dashboard on localhost or at its configured HTTPS address", http.StatusForbidden)
			return
		}
		role := d.currentRole()
		if role == roleHub && r.Method == http.MethodPost && r.URL.Path == ttkScenarioPath && origin == d.publicOrigin.url {
			d.runTTKScenario(w, r)
			return
		}
		session := false
		if d.keycloak != nil {
			if !d.keycloak.authorize(w, r, origin, d.publicOrigin.url, files) {
				return
			}
			session = true
		} else {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/auth/login":
				d.signInOperator(w, r, origin)
				return
			case r.Method == http.MethodGet && r.URL.Path == "/auth/signed-out":
				operatorSignInPage(w, http.StatusOK, "You signed out of AMDTK.")
				return
			case r.Method == http.MethodGet && (r.URL.Path == "/styles.css" || r.URL.Path == "/geist.woff2"):
				files.ServeHTTP(w, r)
				return
			}
			session = d.browserSession(r, origin)
			navigation := r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") &&
				(r.URL.Path == "/" || r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html"))
			browser := r.Header.Get("Sec-Fetch-Mode") != "" || strings.Contains(r.Header.Get("Accept"), "text/html")
			if user, password, ok := r.BasicAuth(); !session && (browser || !ok || !d.operatorAuthorized(user, password)) {
				if navigation {
					operatorSignInPage(w, http.StatusUnauthorized, "")
				} else {
					writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in to AMDTK"})
				}
				return
			}
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			if !dashboardOriginMatches(r, origin) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "submit changes from the dashboard"})
				return
			}
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/logout":
			if d.keycloak != nil {
				d.keycloak.signOut(w, r)
			} else if session {
				d.signOutOperator(w, r, origin)
			} else {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "No active browser session."})
			}
			return
		case r.Method == http.MethodGet && r.URL.Path == "/auth/session":
			writeJSON(w, http.StatusOK, map[string]bool{"keycloak": d.keycloak != nil, "signOut": session})
			return
		case r.Method == http.MethodGet && r.URL.Path == "/session.js":
			files.ServeHTTP(w, r)
			return
		}
		switch role {
		case roleHub:
			mux.ServeHTTP(w, r)
		case roleDFSP:
			dfsp.ServeHTTP(w, r)
		default:
			startup.ServeHTTP(w, r)
		}
	})
}

func (d *dashboard) inventory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	releases, err := d.cluster.releases(ctx, "")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	result := []release{}
	backendDeployed, switchDeployed := d.cluster.hubDeploymentState(releases)
	financeDeployed := false
	for _, item := range releases {
		hub := item.Namespace == d.cluster.namespace &&
			(item.Name == d.cluster.switchRelease || item.Name == d.cluster.backendRelease || item.Name == "mcm")
		simulator := strings.HasPrefix(item.Namespace, "dfsp-") && strings.HasPrefix(item.Chart, "mojaloop-simulator-")
		mcm := strings.HasPrefix(item.Chart, "connection-manager-")
		vault := item.Namespace == vaultNamespace && item.Name == vaultChart
		finance := item.Namespace == d.cluster.namespace && item.Name == financeRelease && item.isChart(financeChart)
		monitoring := item.Namespace == monitoringNamespace && item.Name == monitoringRelease && item.isChart(monitoringChart)
		financeDeployed = financeDeployed || (finance && item.Status == "deployed")
		if hub || simulator || mcm || vault || finance || monitoring {
			result = append(result, item)
		}
	}
	writeJSON(w, http.StatusOK, struct {
		Context         string    `json:"context"`
		Namespace       string    `json:"namespace"`
		HubVersion      string    `json:"hubVersion"`
		AdapterVersion  string    `json:"adapterVersion"`
		BackendDeployed bool      `json:"backendDeployed"`
		SwitchDeployed  bool      `json:"switchDeployed"`
		FinanceDeployed bool      `json:"financeDeployed"`
		Releases        []release `json:"releases"`
	}{d.cluster.context, d.cluster.namespace, hubVersion, simulatorVersion, backendDeployed, switchDeployed, financeDeployed, result})
}

func (c cluster) hubDeploymentState(releases []release) (backend, hub bool) {
	for _, item := range releases {
		if item.Namespace != c.namespace || item.Status != "deployed" {
			continue
		}
		switch item.Name {
		case c.backendRelease:
			backend = backend || item.isChart("example-mojaloop-backend")
		case c.switchRelease:
			hub = hub || item.isChart("mojaloop")
		}
	}
	return backend, hub
}

func (d *dashboard) operation(w http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	current := d.latest
	d.mu.Unlock()
	writeJSON(w, http.StatusOK, current)
}

func (d *dashboard) deploy(w http.ResponseWriter, r *http.Request) {
	var req deploymentRequest
	if !decodeRequest(w, r, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid deployment request"})
		return
	}
	if err := req.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	target := d.configuredCluster()
	d.startOperation(w, req.Component, req.DFSP, "Starting deployment", func(ctx context.Context, progress func(string)) error {
		return target.setup(ctx, req, progress)
	})
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	return decodeBoundedRequest(w, r, target, 4096)
}

func decodeBoundedRequest(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && errors.Is(decoder.Decode(new(any)), io.EOF)
}

func (d *dashboard) startOperation(w http.ResponseWriter, component, dfsp, message string, run func(context.Context, func(string)) error) {
	d.mu.Lock()
	if d.latest.State == "running" {
		d.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "an operation is already running"})
		return
	}
	current := operation{Component: component, DFSP: dfsp, State: "running", Message: message}
	current.appendLog(message)
	d.latest = current
	d.mu.Unlock()
	timeout := 3*d.cluster.timeout + 2*time.Minute
	if component == "setup" || component == "dfsp-deploy" {
		timeout = 3*d.cluster.timeout + 20*time.Minute
	} else if component == "environment" {
		timeout = 7*d.cluster.timeout + 25*time.Minute
	}
	go d.run(timeout, run)
	writeJSON(w, http.StatusAccepted, current)
}

func (d *dashboard) run(timeout time.Duration, run func(context.Context, func(string)) error) {
	ctx, cancel := context.WithTimeout(d.context, timeout)
	defer cancel()
	ctx = context.WithValue(ctx, operationLoggerKey{}, func(line string) {
		d.mu.Lock()
		d.latest.appendLog(line)
		d.mu.Unlock()
	})
	err := run(ctx, func(message string) {
		d.mu.Lock()
		d.latest.Message = message
		d.latest.appendLog(message)
		d.mu.Unlock()
	})
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.latest.State = "failed"
		d.latest.Message = err.Error()
		var input setupInputNeeded
		if errors.As(err, &input) {
			d.latest.State = "waiting"
			d.latest.appendLog(err.Error())
		} else {
			d.latest.appendLog("Failed: " + err.Error())
		}
		return
	}
	d.latest.State = "succeeded"
	d.latest.appendLog("Completed successfully.")
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
