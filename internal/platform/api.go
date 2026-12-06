package platform

import (
	"com.rasul/models"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

type API struct {
	Monitor             *Monitor
	ApplicationsPath    string
	Workers             *WorkerSettings
	Connection          *ManagerConnection
	Config              Config
	Store               *Store
	Swarm               Swarm
	Token, WebhookToken string
	Dashboard           *Dashboard
	mu                  sync.Mutex
	deployMu            sync.Mutex
	mojaloopDeploy      sandboxDeployment
}

func auth(r *http.Request, token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	if e := d.Decode(v); e != nil {
		return e
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}
func (a *API) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	m.HandleFunc("GET /api/v1/routes", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("format") == "snapshot" {
			json.NewEncoder(w).Encode(a.Store.Routing())
			return
		}
		json.NewEncoder(w).Encode(a.Store.Snapshot())
	})
	m.HandleFunc("PUT /api/v1/routes/{app}", a.route)
	m.HandleFunc("POST /api/v1/docker-webhook", a.webhook)
	a.dashboardRoutes(m)
	a.connectionRoutes(m)
	a.workerRoutes(m)
	a.monitoringRoutes(m)
	a.securityRoutes(m)
	m.HandleFunc("GET /api/v1/mojaloop/{view}", a.mojaloopView)
	m.HandleFunc("GET /api/v1/mojaloop/deploy", a.mojaloopDeployment)
	m.HandleFunc("POST /api/v1/mojaloop/deploy", a.startMojaloopDeployment)
	a.applicationRoutes(m)
	m.HandleFunc("POST /api/v1/applications/{app}/deploy", a.manualDeploy)
	m.HandleFunc("DELETE /api/v1/services/{service}", a.removeService)
	m.Handle("GET /", http.FileServer(http.Dir("app/rasul/dist")))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Rasul-Server", "control")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.URL.Path != "/healthz" {
			w.Header().Set("Cache-Control", "no-store")
		}
		m.ServeHTTP(w, r)
	})
}
func (a *API) route(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	var raw json.RawMessage
	if decode(w, r, &raw) != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	var weights map[string]int
	var revisionNames map[string]string
	var envelope struct {
		Weights   map[string]int    `json:"weights"`
		Revisions map[string]string `json:"revisions"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Weights != nil {
		weights = envelope.Weights
		revisionNames = envelope.Revisions
	} else if json.Unmarshal(raw, &weights) != nil {
		http.Error(w, "invalid routing JSON", 400)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.currentConfig()
	app, ok := c.App(r.PathValue("app"))
	if !ok || Validate(c, Routes{app.Name: weights}) != nil {
		http.Error(w, "invalid application or weights", 400)
		return
	}
	app = a.workerApp(app)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	selected := map[string]Release{}
	for tag, weight := range weights {
		if weight > 0 {
			revision, e := a.Store.Revision(app.Name, tag, revisionNames[tag])
			if e != nil {
				http.Error(w, e.Error(), 409)
				return
			}
			if e := a.Swarm.ReadyRevision(ctx, app, tag, revision); e != nil {
				log.Printf("route rejected: %v", e)
				http.Error(w, "service not ready", 409)
				return
			}
			selected[tag] = revision
		}
	}
	if e := a.Store.SetTargets(app.Name, weights, selected); e != nil {
		log.Printf("persist routes: %v", e)
		http.Error(w, "unable to persist routes", 500)
		return
	}
	log.Printf("traffic updated app=%s weights=%v", app.Name, weights)
	w.WriteHeader(204)
}
func (a *API) webhook(w http.ResponseWriter, r *http.Request) {
	if !auth(r, a.WebhookToken) {
		http.Error(w, "unauthorized", 401)
		return
	}
	var p models.DockerWebhook
	if decode(w, r, &p) != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	a.deployApplications(w, r, p.Repository.RepoName, p.PushData.Tag, "")
}

func (a *API) deployApplications(w http.ResponseWriter, r *http.Request, repository, tag, selectedApp string) {
	if !a.deployMu.TryLock() {
		http.Error(w, "deployment busy; retry", 503)
		return
	}
	defer a.deployMu.Unlock()
	apps := a.currentConfig().PushTargets(repository, tag)
	if selectedApp != "" {
		selected := []App{}
		for _, app := range apps {
			if app.Name == selectedApp {
				selected = append(selected, app)
			}
		}
		apps = selected
	}
	if len(apps) == 0 {
		http.Error(w, "repository or tag not allowed", 400)
		return
	}
	for i := range apps {
		apps[i] = a.workerApp(apps[i])
	}
	preflight, cancelPreflight := context.WithTimeout(r.Context(), 30*time.Second)
	for _, app := range apps {
		if a.ApplicationsPath != "" && app.NodeHostname == "" {
			cancelPreflight()
			http.Error(w, "Assign an application worker from Configuration before deploying", 409)
			return
		}
		if err := a.Swarm.Worker(preflight, app); err != nil {
			cancelPreflight()
			log.Printf("worker preflight failed app=%s: %v", app.Name, err)
			http.Error(w, "configured worker unavailable; check node_hostname", 409)
			return
		}
	}
	cancelPreflight()
	resolvedDigest := ""
	if channel(tag) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		var err error
		resolvedDigest, err = a.Swarm.ResolveDigest(ctx, repository, tag)
		cancel()
		if err != nil {
			log.Printf("image resolution failed: %v", err)
			http.Error(w, "unable to resolve channel image; retry", 502)
			return
		}
	}
	for _, app := range apps {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		revision, err := a.Swarm.deployRevision(ctx, app, tag, resolvedDigest)
		cancel()
		if err == nil {
			err = a.Store.Record(app.Name, tag, revision)
		}
		if err != nil {
			log.Printf("deploy failed app=%s: %v", app.Name, err)
			http.Error(w, "deployment failed; retry (completed targets are retained)", 502)
			return
		}
		log.Printf("deployed app=%s tag=%s", app.Name, tag)
	}
	w.WriteHeader(204)
}

func (a *API) manualDeploy(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	var in struct {
		Tag string `json:"tag"`
	}
	if decode(w, r, &in) != nil {
		http.Error(w, "Provide an allowed image tag", 400)
		return
	}
	app, ok := a.currentConfig().App(r.PathValue("app"))
	if !ok {
		http.Error(w, "Unknown application", 404)
		return
	}
	if !allowed(app, in.Tag) {
		http.Error(w, "Image tag is not allowed for this application", 400)
		return
	}
	a.deployApplications(w, r, app.Repository, in.Tag, app.Name)
}
