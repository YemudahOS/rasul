package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"
)

const roleHub = "hub"
const roleDFSP = "dfsp"

func existingHubDashboard(ctx context.Context, target cluster) bool {
	if _, err := os.Stat(target.kubeconfig); err != nil {
		if _, err := os.Stat(k3sAdminConfig); err != nil {
			return false
		}
		target.kubeconfig = k3sAdminConfig
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := target.kubectl(ctx, nil, "-n", target.namespace, "get", "deployment",
		target.switchRelease+"-centralledger-service", "--ignore-not-found", "-o", "name")
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func dashboardRole(path, requested string, existingHub bool) (string, error) {
	if requested != "" && requested != roleHub && requested != roleDFSP {
		return "", errors.New("-role must be hub or dfsp")
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if requested != "" {
			return requested, writeSettings(path, requested)
		}
		if existingHub {
			return roleHub, nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var saved string
	if json.Unmarshal(raw, &saved) != nil || saved != roleHub && saved != roleDFSP {
		return "", errors.New("invalid saved AMDTK dashboard role")
	}
	if requested != "" && requested != saved {
		return "", errors.New("requested dashboard role conflicts with the role already selected on this server")
	}
	return saved, nil
}

func (d *dashboard) currentRole() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.role
}

func serveDashboardAssets(mux *http.ServeMux, static fs.FS, page, script string) {
	files := http.FileServerFS(static)
	mux.Handle("GET /styles.css", files)
	mux.Handle("GET /geist.woff2", files)
	mux.Handle("GET /"+script, files)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, static, page)
	})
}

func (d *dashboard) startupRoutes(static fs.FS) *http.ServeMux {
	mux := http.NewServeMux()
	serveDashboardAssets(mux, static, "startup.html", "startup.js")
	mux.HandleFunc("POST /api/startup", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Role string }
		if !decodeRequest(w, r, &req) || req.Role != roleHub && req.Role != roleDFSP {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select Hub operator or DFSP operator"})
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.role != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "a dashboard role has already been selected"})
			return
		}
		if err := writeSettings(d.roleFile, req.Role); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the AMDTK dashboard role"})
			return
		}
		d.role = req.Role
		writeJSON(w, http.StatusOK, req)
	})
	return mux
}
