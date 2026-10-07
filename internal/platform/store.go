package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type Routes map[string]map[string]int
type Release struct {
	Service string `json:"service"`
	Digest  string `json:"digest,omitempty"`
}
type Releases map[string]map[string]Release
type ReleaseHistory map[string]map[string][]Release
type RoutingSnapshot struct {
	Routes  Routes   `json:"routes"`
	Targets Releases `json:"targets"`
	Apps    []App    `json:"apps"`
}
type diskState struct {
	Version int            `json:"version"`
	Routes  Routes         `json:"routes"`
	Targets Releases       `json:"targets"`
	Latest  Releases       `json:"latest"`
	History ReleaseHistory `json:"history"`
}
type Store struct {
	mu              sync.RWMutex
	Path            string
	Config          Config
	routes          Routes
	targets, latest Releases
	history         ReleaseHistory
}

func Validate(c Config, r Routes) error {
	for name, weights := range r {
		a, ok := c.App(name)
		if !ok {
			return fmt.Errorf("unknown application")
		}
		total := 0
		for tag, w := range weights {
			if !allowed(a, tag) || w < 0 || w > 100 {
				return fmt.Errorf("invalid tag or weight")
			}
			total += w
		}
		if total != 100 {
			return fmt.Errorf("weights must sum to 100")
		}
		if a.TrafficPolicy == "stable-first" {
			stable, latest, testing := weights["stable"], weights["latest"], weights["testing"]
			if (latest > 0 && stable <= latest) || (testing > 0 && latest <= testing) {
				return fmt.Errorf("traffic policy requires stable > latest > testing for active channels")
			}
		}
	}
	return nil
}
func clone(r Routes) Routes {
	out := Routes{}
	for n, weights := range r {
		out[n] = map[string]int{}
		for t, w := range weights {
			out[n][t] = w
		}
	}
	return out
}
func cloneReleases(r Releases) Releases {
	out := Releases{}
	for n, versions := range r {
		out[n] = map[string]Release{}
		for t, v := range versions {
			out[n][t] = v
		}
	}
	return out
}
func cloneHistory(h ReleaseHistory) ReleaseHistory {
	out := ReleaseHistory{}
	for n, versions := range h {
		out[n] = map[string][]Release{}
		for t, v := range versions {
			out[n][t] = append([]Release(nil), v...)
		}
	}
	return out
}
func OpenStore(path string, c Config) (*Store, error) {
	s := &Store{Path: path, Config: c, routes: Routes{}, targets: Releases{}, latest: Releases{}, history: ReleaseHistory{}}
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return s, nil
	}
	if e != nil {
		return nil, e
	}
	var envelope map[string]json.RawMessage
	if e = json.Unmarshal(b, &envelope); e != nil {
		return nil, e
	}
	var version int
	_ = json.Unmarshal(envelope["version"], &version)
	if version != 0 {
		if version != 1 {
			return nil, fmt.Errorf("unsupported state version")
		}
		var state diskState
		if e = json.Unmarshal(b, &state); e != nil {
			return nil, e
		}
		s.routes = state.Routes
		s.targets = state.Targets
		s.latest = state.Latest
		s.history = state.History
	} else {
		if e = json.Unmarshal(b, &s.routes); e != nil {
			return nil, e
		}
	}
	if e = Validate(c, s.routes); e != nil {
		return nil, e
	}
	for _, index := range []Releases{s.targets, s.latest} {
		for n, versions := range index {
			a, ok := c.App(n)
			if !ok {
				return nil, fmt.Errorf("unknown release application")
			}
			for t, v := range versions {
				if !validRelease(a, t, v) {
					return nil, fmt.Errorf("invalid release target")
				}
			}
		}
	}
	for n, versions := range s.history {
		a, ok := c.App(n)
		if !ok {
			return nil, fmt.Errorf("unknown release history application")
		}
		for t, list := range versions {
			for _, v := range list {
				if !validRelease(a, t, v) {
					return nil, fmt.Errorf("invalid release history")
				}
			}
		}
	}
	return s, nil
}
func validRelease(a App, t string, v Release) bool {
	return allowed(a, t) && ((v.Digest == "" && !channel(t) && v.Service == ServiceName(a, t)) || (digestRE.MatchString(v.Digest) && v.Service == RevisionServiceName(a, t, v.Digest)))
}
func (s *Store) Snapshot() Routes { s.mu.RLock(); defer s.mu.RUnlock(); return clone(s.routes) }
func (s *Store) Routing() RoutingSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return RoutingSnapshot{Routes: clone(s.routes), Targets: cloneReleases(s.targets), Apps: copyApps(s.Config.Apps)}
}
func (s *Store) Releases() (Releases, ReleaseHistory) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneReleases(s.latest), cloneHistory(s.history)
}
func (s *Store) Revision(name, tag, service string) (Release, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.Config.App(name)
	if !ok || !allowed(a, tag) {
		return Release{}, fmt.Errorf("unknown app or tag")
	}
	if service != "" {
		for _, v := range s.history[name][tag] {
			if v.Service == service {
				return v, nil
			}
		}
		return Release{}, fmt.Errorf("unknown revision")
	}
	if v, ok := s.latest[name][tag]; ok {
		return v, nil
	}
	if !channel(tag) {
		return Release{Service: ServiceName(a, tag)}, nil
	}
	return Release{}, fmt.Errorf("channel %s has not been deployed", tag)
}
func (s *Store) stateLocked() diskState {
	return diskState{1, clone(s.routes), cloneReleases(s.targets), cloneReleases(s.latest), cloneHistory(s.history)}
}
func (s *Store) persistLocked(state diskState) error {
	b, e := json.Marshal(state)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(s.Path), ".routes-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e != nil {
		f.Close()
		return e
	}
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), s.Path); e != nil {
		return e
	}
	s.routes = state.Routes
	s.targets = state.Targets
	s.latest = state.Latest
	s.history = state.History
	return nil
}
func (s *Store) Record(name, tag string, v Release) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Config.App(name)
	if !ok || !validRelease(a, tag, v) {
		return fmt.Errorf("invalid deployed revision")
	}
	state := s.stateLocked()
	if state.Latest[name] == nil {
		state.Latest[name] = map[string]Release{}
	}
	if state.History[name] == nil {
		state.History[name] = map[string][]Release{}
	}
	state.Latest[name][tag] = v
	found := false
	for _, old := range state.History[name][tag] {
		if old == v {
			found = true
		}
	}
	if !found {
		state.History[name][tag] = append(state.History[name][tag], v)
	}
	return s.persistLocked(state)
}
func (s *Store) Set(name string, weights map[string]int) error {
	return s.SetTargets(name, weights, nil)
}
func (s *Store) SetTargets(name string, weights map[string]int, selected map[string]Release) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.stateLocked()
	state.Routes[name] = clone(Routes{name: weights})[name]
	if e := Validate(s.Config, state.Routes); e != nil {
		return e
	}
	a, _ := s.Config.App(name)
	next := map[string]Release{}
	for t, w := range weights {
		if w == 0 {
			continue
		}
		v, ok := selected[t]
		if !ok {
			v = state.Latest[name][t]
			if v.Service == "" && !channel(t) {
				v = Release{Service: ServiceName(a, t)}
			}
		}
		if !validRelease(a, t, v) {
			return fmt.Errorf("missing or invalid revision for %s", t)
		}
		next[t] = v
	}
	state.Targets[name] = next
	return s.persistLocked(state)
}
