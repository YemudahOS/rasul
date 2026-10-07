package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

func copyApps(apps []App) []App {
	out := make([]App, len(apps))
	for i, app := range apps {
		out[i] = app
		out[i].Tags = append([]string(nil), app.Tags...)
		out[i].DefaultWeights = clone(Routes{"weights": app.DefaultWeights})["weights"]
	}
	return out
}

func (a *API) currentConfig() Config {
	a.Store.mu.RLock()
	defer a.Store.mu.RUnlock()
	c := a.Store.Config
	c.Apps = copyApps(c.Apps)
	return c
}

// Once created, this file is authoritative, including an explicitly empty list.
func loadApplications(c Config, path, statePath string) (Config, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(b, &c.Apps); err != nil {
			return c, err
		}
		if c.Apps == nil {
			return c, fmt.Errorf("applications file must contain an array")
		}
		return c, validateApplications(c)
	}
	if !os.IsNotExist(err) {
		return c, err
	}
	state, err := os.ReadFile(statePath)
	if err != nil && !os.IsNotExist(err) {
		return c, err
	}
	apps := make([]App, 0, len(c.Apps))
	for _, app := range c.Apps {
		// Remove only shipped placeholders with no persisted traffic or revisions.
		if defaultApplication(app) && !bytes.Contains(state, []byte(`"`+app.Name+`"`)) {
			continue
		}
		apps = append(apps, app)
	}
	c.Apps = apps
	if err = validateApplications(c); err != nil {
		return c, err
	}
	b, err = json.Marshal(apps)
	if err == nil {
		err = writeWorkerSettings(path, b)
	}
	return c, err
}

func defaultApplication(app App) bool {
	switch app.Name {
	case "funds-orange":
		return app.Host == "orange.example.com" && (app.Repository == "yemudah/funds-collection-service" || app.Repository == "yemudah/funds-orange") && (app.NodeHostname == "" || app.NodeHostname == "orange-worker")
	case "funds-mtn":
		return app.Host == "mtn.example.com" && app.Repository == "yemudah/funds-collection-service" && app.NodeHostname == "mtn-worker"
	case "vas-smsc":
		return app.Host == "smsc.example.com" && app.Repository == "yemudah/vas-smsc-service" && app.NodeHostname == "smsc-worker"
	}
	return false
}

func (a *API) applicationRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/applications", a.createApplication)
	m.HandleFunc("DELETE /api/v1/applications/{app}", a.deleteApplication)
}

func (a *API) changeApplications(w http.ResponseWriter, r *http.Request, change func(Config) (Config, error)) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if a.ApplicationsPath == "" {
		http.Error(w, "Application settings unavailable", 503)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "A deployment or cluster update is running. Try again shortly.", 409)
		return
	}
	defer a.deployMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	c, err := change(a.currentConfig())
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	if err = validateApplications(c); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	b, err := json.Marshal(c.Apps)
	if err == nil {
		err = writeWorkerSettings(a.ApplicationsPath, b)
	}
	if err != nil {
		http.Error(w, "Cannot persist application settings. Check state permissions.", 500)
		return
	}
	a.Store.mu.Lock()
	a.Store.Config = c
	a.Store.mu.Unlock()
	w.WriteHeader(204)
}

func (a *API) createApplication(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	var app App
	if decode(w, r, &app) != nil {
		http.Error(w, "Invalid application JSON", 400)
		return
	}
	// Worker assignment is a separate verified operation through /workers/{app}.
	if app.NodeHostname != "" {
		http.Error(w, "Create the application, then select a worker in Application placement", 400)
		return
	}
	a.changeApplications(w, r, func(c Config) (Config, error) {
		if _, exists := c.App(app.Name); exists {
			return c, fmt.Errorf("Application name already exists")
		}
		c.Apps = append(c.Apps, app)
		return c, nil
	})
}

func (a *API) deleteApplication(w http.ResponseWriter, r *http.Request) {
	a.changeApplications(w, r, func(c Config) (Config, error) {
		name := r.PathValue("app")
		if _, exists := c.App(name); !exists {
			return c, fmt.Errorf("Unknown application")
		}
		latest, history := a.Store.Releases()
		routing := a.Store.Routing()
		if len(latest[name]) > 0 || len(history[name]) > 0 || len(routing.Routes[name]) > 0 || len(routing.Targets[name]) > 0 {
			return c, fmt.Errorf("This application has traffic or deployed revisions. Retire its services through a planned migration before removing it")
		}
		apps := make([]App, 0, len(c.Apps)-1)
		for _, app := range c.Apps {
			if app.Name != name {
				apps = append(apps, app)
			}
		}
		// Remove saved placement before allowing this name to be reused.
		if a.Workers != nil {
			a.Workers.mu.Lock()
			defer a.Workers.mu.Unlock()
			next := map[string]string{}
			for key, host := range a.Workers.placements {
				if key != name {
					next[key] = host
				}
			}
			b, _ := json.Marshal(next)
			if err := writeWorkerSettings(a.Workers.path, b); err != nil {
				return c, fmt.Errorf("Cannot clear saved worker assignment")
			}
			a.Workers.placements = next
		}
		c.Apps = apps
		return c, nil
	})
}
