package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

var serviceNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}-[a-f0-9]{24}$`)

func (a *API) removeService(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	name := r.PathValue("service")
	if !serviceNameRE.MatchString(name) {
		http.Error(w, "Select a Rasul application service", 400)
		return
	}
	if !a.deployMu.TryLock() {
		http.Error(w, "A deployment or cluster update is running. Try again shortly.", 409)
		return
	}
	defer a.deployMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot := a.Store.Routing()
	c := a.currentConfig()
	for app, weights := range snapshot.Routes {
		definition, _ := c.App(app)
		for tag, weight := range weights {
			if weight <= 0 {
				continue
			}
			target := snapshot.Targets[app][tag].Service
			if target == "" && !channel(tag) {
				target = ServiceName(definition, tag)
			}
			if target == name {
				http.Error(w, "This service is receiving traffic. Route traffic to another ready revision before removing it.", 409)
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	b, err := a.Swarm.Runner.Run(ctx, "docker", "service", "ls", "--filter", "name="+name, "--format", "{{.Name}}")
	if err != nil {
		http.Error(w, "Cannot reach the manager to verify this service", 502)
		return
	}
	if slices.Contains(strings.Fields(string(b)), name) {
		b, err = a.Swarm.Runner.Run(ctx, "docker", "service", "inspect", name)
		if err != nil {
			http.Error(w, "Cannot inspect this service. Refresh inventory and retry.", 502)
			return
		}
		var services []struct {
			Spec struct {
				Name         string
				Labels       map[string]string
				TaskTemplate struct{ ContainerSpec struct{ Image string } }
			}
		}
		if json.Unmarshal(b, &services) != nil || len(services) != 1 {
			http.Error(w, "Invalid service inspection", 502)
			return
		}
		spec := services[0].Spec
		app, ok := c.App(spec.Labels["rasul.app"])
		tag := spec.Labels["rasul.version"]
		revision := Release{Service: name, Digest: spec.Labels["rasul.digest"]}
		expected := app.Repository + ":" + tag
		imageMatches := spec.TaskTemplate.ContainerSpec.Image == expected || strings.HasPrefix(spec.TaskTemplate.ContainerSpec.Image, expected+"@sha256:")
		if revision.Digest != "" {
			imageMatches = spec.TaskTemplate.ContainerSpec.Image == app.Repository+"@"+revision.Digest
		}
		if !ok || spec.Name != name || spec.Labels["rasul.managed"] != "true" || !validRelease(app, tag, revision) || !imageMatches {
			http.Error(w, "This service is not owned by a configured Rasul application", 409)
			return
		}
		if _, err = a.Swarm.Runner.Run(ctx, "docker", "service", "rm", name); err != nil {
			log.Printf("service removal failed service=%s: %v", name, err)
			http.Error(w, "Docker could not remove this service. Refresh inventory before retrying.", 502)
			return
		}
	} else if !a.Store.knowsService(name) {
		http.Error(w, "Service not found", 404)
		return
	}
	if err = a.Store.forgetService(name); err != nil {
		log.Printf("removed service state cleanup failed service=%s: %v", name, err)
		http.Error(w, "Service removed, but deployment history could not be saved. Check state permissions and retry this removal.", 500)
		return
	}
	log.Printf("removed service=%s", name)
	w.WriteHeader(204)
}

func (s *Store) knowsService(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, tags := range s.history {
		for _, list := range tags {
			for _, revision := range list {
				if revision.Service == name {
					return true
				}
			}
		}
	}
	for _, tags := range s.latest {
		for _, revision := range tags {
			if revision.Service == name {
				return true
			}
		}
	}
	return false
}

func (s *Store) forgetService(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.stateLocked()
	for app, tags := range state.Targets {
		for tag, revision := range tags {
			if revision.Service == name {
				if state.Routes[app][tag] > 0 {
					return fmt.Errorf("service is receiving traffic")
				}
				delete(tags, tag)
			}
		}
		if len(tags) == 0 {
			delete(state.Targets, app)
		}
	}
	for app, tags := range state.History {
		for tag, list := range tags {
			remaining := make([]Release, 0, len(list))
			for _, revision := range list {
				if revision.Service != name {
					remaining = append(remaining, revision)
				}
			}
			if len(remaining) == 0 {
				delete(tags, tag)
			} else {
				tags[tag] = remaining
			}
		}
		if len(tags) == 0 {
			delete(state.History, app)
		}
	}
	for app, tags := range state.Latest {
		for tag, revision := range tags {
			if revision.Service == name {
				list := state.History[app][tag]
				if len(list) == 0 {
					delete(tags, tag)
				} else {
					tags[tag] = list[len(list)-1]
				}
			}
		}
		if len(tags) == 0 {
			delete(state.Latest, app)
		}
	}
	return s.persistLocked(state)
}
