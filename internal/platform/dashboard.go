package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type Dashboard struct {
	mu           sync.Mutex
	PasswordHash [32]byte
	sessions     map[string]time.Time
	attempts     int
	window       time.Time
}

func NewDashboard() (*Dashboard, error) {
	passwordFile := os.Getenv("RASUL_ROOT_PASSWORD_FILE")
	if passwordFile == "" {
		passwordFile = "root-password.txt"
	}
	password := os.Getenv("RASUL_ROOT_PASSWORD")
	if password == "" {
		b, e := os.ReadFile(passwordFile)
		if os.IsNotExist(e) {
			raw := make([]byte, 48)
			if _, e = rand.Read(raw); e != nil {
				return nil, e
			}
			password = base64.RawURLEncoding.EncodeToString(raw)
			f, e := os.OpenFile(passwordFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if e != nil {
				return nil, e
			}
			_, e = f.WriteString(password + "\n")
			closeErr := f.Close()
			if e != nil {
				return nil, e
			}
			if closeErr != nil {
				return nil, closeErr
			}
		} else if e != nil {
			return nil, e
		} else {
			password = strings.TrimSpace(string(b))
		}
	}
	if len(password) < 32 {
		return nil, fmt.Errorf("RASUL_ROOT_PASSWORD must be at least 32 characters")
	}
	return &Dashboard{PasswordHash: sha256.Sum256([]byte(password)), sessions: map[string]time.Time{}}, nil
}
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, e := url.Parse(origin)
	return e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host == r.Host
}
func (a *API) authorized(r *http.Request) bool {
	if auth(r, a.Token) {
		return true
	}
	if a.Dashboard == nil {
		return false
	}
	if r.Method != "GET" && !sameOrigin(r) {
		return false
	}
	cookie, e := r.Cookie("rasul_session")
	if e != nil {
		return false
	}
	a.Dashboard.mu.Lock()
	defer a.Dashboard.mu.Unlock()
	expiry, ok := a.Dashboard.sessions[cookie.Value]
	return ok && time.Now().Before(expiry)
}
func (a *API) dashboardRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/login", func(w http.ResponseWriter, r *http.Request) {
		if a.Dashboard == nil || !sameOrigin(r) {
			http.Error(w, "login unavailable", 403)
			return
		}
		var body struct{ Username, Password string }
		if decode(w, r, &body) != nil {
			http.Error(w, "invalid credentials", 400)
			return
		}
		d := a.Dashboard
		d.mu.Lock()
		defer d.mu.Unlock()
		now := time.Now()
		if now.Sub(d.window) > time.Minute {
			d.window = now
			d.attempts = 0
		}
		if d.attempts >= 10 {
			http.Error(w, "Too many attempts. Try again in a minute.", 429)
			return
		}
		d.attempts++
		h := sha256.Sum256([]byte(body.Password))
		if body.Username != "root" || subtle.ConstantTimeCompare(h[:], d.PasswordHash[:]) != 1 {
			http.Error(w, "Incorrect username or password.", 401)
			return
		}
		for key, expiry := range d.sessions {
			if now.After(expiry) {
				delete(d.sessions, key)
			}
		}
		if len(d.sessions) >= 100 {
			http.Error(w, "session limit reached", 429)
			return
		}
		raw := make([]byte, 32)
		if _, e := rand.Read(raw); e != nil {
			http.Error(w, "login unavailable", 500)
			return
		}
		session := base64.RawURLEncoding.EncodeToString(raw)
		d.sessions[session] = now.Add(8 * time.Hour)
		http.SetCookie(w, &http.Cookie{Name: "rasul_session", Value: session, Path: "/", HttpOnly: true, Secure: r.TLS != nil || os.Getenv("RASUL_SECURE_COOKIES") == "true", SameSite: http.SameSiteStrictMode, MaxAge: 28800})
		w.WriteHeader(204)
	})
	m.HandleFunc("POST /api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		if c, e := r.Cookie("rasul_session"); e == nil && a.Dashboard != nil {
			a.Dashboard.mu.Lock()
			delete(a.Dashboard.sessions, c.Value)
			a.Dashboard.mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: "rasul_session", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		w.WriteHeader(204)
	})
	m.HandleFunc("GET /api/v1/dashboard", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		latest, history := a.Store.Releases()
		manager := a.Config.Manager
		if a.Connection != nil {
			manager = a.Connection.snapshot().Manager
		}
		routing := a.Store.Routing()
		json.NewEncoder(w).Encode(map[string]any{"username": "root", "network": a.Config.Network, "manager": manager, "apps": a.workerApps(), "routes": routing.Routes, "targets": routing.Targets, "releases": latest, "history": history})
	})
	m.HandleFunc("GET /api/v1/services", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		b, e := a.Swarm.Runner.Run(ctx, "docker", "service", "ls", "--filter", "label=rasul.managed=true", "--format", "{{json .}}")
		if e != nil {
			log.Printf("manager inventory: %v", e)
			message := "Cannot reach the Swarm manager. Check container logs for the SSH or Docker error."
			if _, ok := a.Swarm.Runner.(SSH); ok {
				if strings.HasPrefix(e.Error(), "Swarm manager is not configured:") || strings.Contains(e.Error(), "file is missing or unreadable") || strings.Contains(e.Error(), "must be a nonempty regular file") {
					message = e.Error()
				}
			}
			http.Error(w, message, 502)
			return
		}
		items := []json.RawMessage{}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.TrimSpace(line) != "" {
				if !json.Valid([]byte(line)) {
					http.Error(w, "Invalid manager response", 502)
					return
				}
				items = append(items, json.RawMessage(line))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(items)
	})
	m.HandleFunc("GET /api/v1/logs/{app}/{tag}", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		app, ok := a.currentConfig().App(r.PathValue("app"))
		tag := r.PathValue("tag")
		if !ok || !allowed(app, tag) {
			http.Error(w, "unknown service", 404)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		revision, e := a.Store.Revision(app.Name, tag, r.URL.Query().Get("revision"))
		if e != nil {
			http.Error(w, e.Error(), 404)
			return
		}
		b, e := a.Swarm.Runner.Run(ctx, "docker", "service", "logs", "--tail", "200", "--timestamps", revision.Service)
		if e != nil {
			http.Error(w, "Logs unavailable. Check that this version is deployed and uses a supported logging driver.", 502)
			return
		}
		if len(b) > 1<<20 {
			b = b[len(b)-(1<<20):]
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write(b)
	})
}
