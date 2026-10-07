package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
)

type App struct {
	Name           string         `json:"name"`
	Repository     string         `json:"repository"`
	Host           string         `json:"host"`
	Port           int            `json:"port"`
	Replicas       int            `json:"replicas"`
	Tags           []string       `json:"tags"`
	NodeHostname   string         `json:"node_hostname,omitempty"`
	DefaultWeights map[string]int `json:"default_weights,omitempty"`
	TrafficPolicy  string         `json:"traffic_policy,omitempty"`
}
type Config struct {
	SSHPasswordFile string `json:"ssh_password_file,omitempty"`
	SSHPort         int    `json:"ssh_port,omitempty"`
	Network         string `json:"network"`
	Manager         string `json:"manager"`
	Identity        string `json:"identity"`
	KnownHosts      string `json:"known_hosts"`
	Apps            []App  `json:"apps"`
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
var repoRE = regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*$`)
var tagRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var hostRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
var managerRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]*@[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
var nodeHostnameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)
var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func LoadConfig(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, e
	}
	if e = json.Unmarshal(b, &c); e != nil {
		return c, e
	}
	if !nameRE.MatchString(c.Network) || !managerRE.MatchString(c.Manager) || (c.Identity == "" && c.SSHPasswordFile == "") || c.KnownHosts == "" || c.SSHPort < 0 || c.SSHPort > 65535 {
		return c, fmt.Errorf("invalid network or SSH configuration")
	}
	return c, validateApplications(c)
}
func validateApplications(c Config) error {
	names, hosts := map[string]bool{}, map[string]bool{}
	for _, a := range c.Apps {
		if !nameRE.MatchString(a.Name) || !repoRE.MatchString(a.Repository) || !hostRE.MatchString(a.Host) || a.Port < 1 || a.Port > 65535 || a.Replicas < 1 || len(a.Tags) == 0 || names[a.Name] || hosts[a.Host] || (a.NodeHostname != "" && !nodeHostnameRE.MatchString(a.NodeHostname)) {
			return fmt.Errorf("invalid or duplicate app %q", a.Name)
		}
		names[a.Name] = true
		hosts[a.Host] = true
		seenTags := map[string]bool{}
		for _, t := range a.Tags {
			if !tagRE.MatchString(t) || seenTags[t] {
				return fmt.Errorf("invalid tag")
			}
			seenTags[t] = true
		}
		if a.TrafficPolicy != "" && a.TrafficPolicy != "stable-first" {
			return fmt.Errorf("unknown traffic policy")
		}
		if a.TrafficPolicy == "stable-first" && (len(a.Tags) != 3 || !allowed(a, "stable") || !allowed(a, "latest") || !allowed(a, "testing")) {
			return fmt.Errorf("stable-first requires stable, latest and testing tags")
		}
		if len(a.DefaultWeights) > 0 {
			if err := Validate(c, Routes{a.Name: a.DefaultWeights}); err != nil {
				return fmt.Errorf("invalid default weights for %s: %w", a.Name, err)
			}
		}
	}
	return nil
}
func ServiceName(a App, t string) string {
	h := sha256.Sum256([]byte(a.Repository + ":" + t))
	return a.Name + "-" + hex.EncodeToString(h[:12])
}
func channel(tag string) bool { return tag == "stable" || tag == "latest" || tag == "testing" }
func RevisionServiceName(a App, tag, digest string) string {
	h := sha256.Sum256([]byte(a.Repository + ":" + tag + "@" + digest))
	return a.Name + "-" + hex.EncodeToString(h[:12])
}
func (c Config) App(n string) (App, bool) {
	for _, a := range c.Apps {
		if a.Name == n {
			return a, true
		}
	}
	return App{}, false
}
func (c Config) PushTargets(repository, tag string) []App {
	var apps []App
	for _, app := range c.Apps {
		if app.Repository == repository && allowed(app, tag) {
			apps = append(apps, app)
		}
	}
	return apps
}
func allowed(a App, t string) bool {
	for _, v := range a.Tags {
		if v == t {
			return true
		}
	}
	return false
}
