package platform

import (
	"com.rasul/internal/monitoring"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"
)

func (a *API) monitorRequestLogs(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	id, container := r.PathValue("node"), r.PathValue("container")
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	worker, ok := m.disk.Workers[id]
	if !ok || worker.Report == nil || worker.Status == "revoked" || time.Since(worker.LastSeen) > monitoring.StaleAfter {
		http.Error(w, "Worker monitoring is not current. Restore reporting before requesting container logs", 409)
		return
	}
	found := false
	for _, c := range worker.Report.Containers {
		if c.ID == container {
			found = true
		}
	}
	if !found {
		http.Error(w, "Container is not in the latest worker inventory", 400)
		return
	}
	active := 0
	for key, request := range m.logs {
		if time.Since(request.Created) > 3*time.Minute {
			delete(m.logs, key)
		} else if request.Node == id && !request.Ready {
			active++
		}
	}
	if active >= 2 || len(m.logs) >= 100 {
		http.Error(w, "Log request queue is busy. Wait for existing requests", 429)
		return
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		http.Error(w, "Cannot create log request", 500)
		return
	}
	requestID := hex.EncodeToString(secret)
	m.logs[requestID] = monitorLog{Request: monitoring.LogRequest{ID: requestID, Container: container}, Node: id, Created: time.Now()}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(202)
	json.NewEncoder(w).Encode(map[string]string{"id": requestID})
}
func (a *API) monitorLogs(w http.ResponseWriter, r *http.Request) {
	if !a.monitorAuthorized(w, r) {
		return
	}
	m := a.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	request, ok := m.logs[r.PathValue("request")]
	if !ok || time.Since(request.Created) > 3*time.Minute {
		http.Error(w, "Log request expired. Request logs again", 410)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ready": request.Ready, "text": request.Text, "error": request.Error})
}
