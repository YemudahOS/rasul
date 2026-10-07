package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func logConnectionError(err error) { log.Printf("manager connection test: %v", err) }

type ManagerConnection struct {
	mu     sync.RWMutex
	config Config
	path   string
	probe  func(context.Context, Config) ([]byte, error)
}

type connectionInput struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Port     int    `json:"port"`
	Password string `json:"password"`
}

func openConnection(c Config, path string) (*ManagerConnection, error) {
	m := &ManagerConnection{config: c, path: path}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	var saved struct {
		Manager, Identity, KnownHosts string
		PasswordFile                  string
		Port                          int
	}
	if err := json.Unmarshal(b, &saved); err != nil {
		return nil, err
	}
	if !managerRE.MatchString(saved.Manager) || saved.Port < 1 || saved.Port > 65535 || (saved.Identity == "" && saved.PasswordFile == "") || saved.KnownHosts == "" {
		return nil, fmt.Errorf("invalid persisted manager connection")
	}
	m.config.Manager, m.config.Identity, m.config.KnownHosts, m.config.SSHPort = saved.Manager, saved.Identity, saved.KnownHosts, saved.Port
	m.config.SSHPasswordFile = saved.PasswordFile
	return m, nil
}
func (m *ManagerConnection) snapshot() Config { m.mu.RLock(); defer m.mu.RUnlock(); return m.config }
func (m *ManagerConnection) Run(ctx context.Context, args ...string) ([]byte, error) {
	return (SSH{m.snapshot()}).Run(ctx, args...)
}
func (m *ManagerConnection) check(ctx context.Context, c Config) ([]byte, error) {
	if m.probe != nil {
		return m.probe(ctx, c)
	}
	return (SSH{c}).Run(ctx, "docker", "info", "--format", "{{json .Swarm}}")
}
func (m *ManagerConnection) view() map[string]any {
	c := m.snapshot()
	parts := strings.SplitN(c.Manager, "@", 2)
	port := c.SSHPort
	if port == 0 {
		port = 22
	}
	return map[string]any{"username": parts[0], "host": parts[1], "port": port, "has_credentials": readable(c.SSHPasswordFile) || (readable(c.Identity) && readable(c.KnownHosts))}
}
func readable(path string) bool { b, e := os.ReadFile(path); return e == nil && len(b) > 0 }

func (m *ManagerConnection) candidate(in connectionInput) (Config, string, error) {
	c := m.snapshot()
	target := in.Username + "@" + in.Host
	if !managerRE.MatchString(target) || in.Port < 1 || in.Port > 65535 {
		return c, "", fmt.Errorf("provide a valid SSH username, hostname/IP and port (1–65535)")
	}
	c.Manager, c.SSHPort = target, in.Port
	if in.Password == "" {
		if c.SSHPasswordFile != "" {
			b, err := os.ReadFile(c.SSHPasswordFile)
			if err != nil || len(b) == 0 {
				return c, "", fmt.Errorf("enter the SSH account password for the first connection")
			}
			in.Password = strings.TrimSuffix(string(b), "\n")
		} else {
			if !(readable(c.Identity) && readable(c.KnownHosts)) {
				return c, "", fmt.Errorf("enter the SSH account password for the first connection")
			}
			return c, "", nil
		}
	}
	if len(in.Password) > 4096 || strings.ContainsAny(in.Password, "\r\n\x00") {
		return c, "", fmt.Errorf("SSH password must be at most 4096 bytes and contain no newline or NUL characters")
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0700); err != nil {
		return c, "", err
	}
	dir, err := os.MkdirTemp(filepath.Dir(m.path), "ssh-")
	if err != nil {
		return c, "", err
	}
	previousHosts, readErr := os.ReadFile(c.KnownHosts)
	if readErr != nil && !os.IsNotExist(readErr) {
		os.RemoveAll(dir)
		return c, "", fmt.Errorf("cannot read stored host identity")
	}
	c.SSHPasswordFile, c.KnownHosts = filepath.Join(dir, "password"), filepath.Join(dir, "known_hosts")
	c.Identity = ""
	if err = os.WriteFile(c.SSHPasswordFile, []byte(in.Password+"\n"), 0600); err == nil {
		err = os.WriteFile(c.KnownHosts, previousHosts, 0600)
	}
	if err != nil {
		os.RemoveAll(dir)
		return c, "", err
	}
	return c, dir, nil
}

func (a *API) connectionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/manager", func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		if a.Connection == nil {
			http.Error(w, "connection setup unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(a.Connection.view())
	})
	for _, action := range []string{"test", "connect"} {
		mux.HandleFunc("POST /api/v1/manager/"+action, func(w http.ResponseWriter, r *http.Request) {
			if !a.authorized(r) {
				http.Error(w, "unauthorized", 401)
				return
			}
			if a.Connection == nil {
				http.Error(w, "connection setup unavailable", 503)
				return
			}
			if !a.deployMu.TryLock() {
				http.Error(w, "A deployment or connection update is running. Try again shortly.", 409)
				return
			}
			defer a.deployMu.Unlock()
			var in connectionInput
			if decode(w, r, &in) != nil {
				http.Error(w, "invalid connection settings", 400)
				return
			}
			c, dir, err := a.Connection.candidate(in)
			if dir != "" {
				defer func() {
					if dir != "" {
						os.RemoveAll(dir)
					}
				}()
			}
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			b, err := a.Connection.check(ctx, c)
			if err != nil {
				http.Error(w, "Connection failed. Check the address, SSH username/password, password login availability, and Docker permissions. A changed host identity is rejected. Details are in container logs.", 502)
				logConnectionError(err)
				return
			}
			var swarm struct {
				LocalNodeState   string
				ControlAvailable bool
			}
			if err := json.Unmarshal(b, &swarm); err != nil {
				log.Printf("manager check: invalid Docker response: %v", err)
				http.Error(w, "SSH connected, but Docker returned an unreadable status response. Check container logs and the remote shell startup output.", 502)
				return
			}
			if swarm.LocalNodeState != "active" || !swarm.ControlAvailable {
				http.Error(w, "SSH connected, but this host is not an active Docker Swarm manager.", 409)
				return
			}
			if action == "connect" {
				a.mu.Lock()
				defer a.mu.Unlock()
				saved := struct {
					Manager, Identity, KnownHosts string
					PasswordFile                  string
					Port                          int
				}{c.Manager, c.Identity, c.KnownHosts, c.SSHPasswordFile, c.SSHPort}
				data, _ := json.Marshal(saved)
				if err = os.MkdirAll(filepath.Dir(a.Connection.path), 0700); err == nil {
					var f *os.File
					f, err = os.CreateTemp(filepath.Dir(a.Connection.path), ".manager-")
					if err == nil {
						name := f.Name()
						defer os.Remove(name)
						err = f.Chmod(0600)
						if err == nil {
							_, err = f.Write(data)
						}
						closeErr := f.Close()
						if err == nil {
							err = closeErr
						}
						if err == nil {
							err = os.Rename(name, a.Connection.path)
						}
					}
				}
				if err != nil {
					http.Error(w, "Cannot persist manager connection; verify state volume permissions.", 500)
					return
				}
				a.Connection.mu.Lock()
				a.Connection.config = c
				a.Connection.mu.Unlock()
				dir = ""
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"status": "connected", "manager": c.Manager, "port": strconv.Itoa(c.SSHPort)})
		})
	}
}
