package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const managedMCMIngress = "rasul-mcm-browser"

type mcmHTTPPath struct {
	Path     string `json:"path"`
	PathType string `json:"pathType"`
	Backend  struct {
		Service struct {
			Name string `json:"name"`
			Port struct {
				Number int `json:"number"`
			} `json:"port"`
		} `json:"service"`
	} `json:"backend"`
}

func mcmPaths() []mcmHTTPPath {
	paths := make([]mcmHTTPPath, 2)
	paths[0].Path, paths[0].Backend.Service.Name, paths[0].Backend.Service.Port.Number = "/api", mcmFullName+"-api", 3001
	paths[1].Path, paths[1].Backend.Service.Name, paths[1].Backend.Service.Port.Number = "/", mcmFullName+"-ui", 8080
	for i := range paths {
		paths[i].PathType = "Prefix"
	}
	return paths
}

func (c cluster) ensureMCMIngress(ctx context.Context, address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return errors.New("a Connection Manager HTTPS hostname is required")
	}
	host := u.Hostname()
	api, ui := mcmFullName+"-api", mcmFullName+"-ui"
	services, err := c.serviceNames(ctx, mcmNamespace, api, ui)
	if err != nil {
		return err
	}
	if !services[api] || !services[ui] {
		return errors.New("install the Connection Manager API and UI services before configuring their routes")
	}
	chartIngress := mcmFullName + "-ingress"
	scope := []string{"--namespace", mcmNamespace}
	raw, err := c.kubectl(ctx, nil, append(scope, "get", "ingress", chartIngress, "--ignore-not-found", "-o", "json")...)
	if err != nil {
		return err
	}
	paths := mcmPaths()
	if len(raw) == 0 {
		// Use a separate name so a future Helm upgrade can create its own ingress.
		raw, err := c.kubectl(ctx, nil, append(scope, "get", "ingress", managedMCMIngress, "--ignore-not-found", "-o", "json")...)
		if err != nil {
			return err
		}
		if len(raw) != 0 {
			return c.updateMCMIngress(ctx, raw, managedMCMIngress, host, paths)
		}
		manifest := map[string]any{
			"apiVersion": "networking.k8s.io/v1", "kind": "Ingress",
			"metadata": map[string]any{"name": managedMCMIngress, "labels": map[string]string{"app.kubernetes.io/managed-by": "Rasul"}},
			"spec": map[string]any{"ingressClassName": "traefik",
				"rules": []any{map[string]any{"host": host, "http": map[string]any{"paths": paths}}}},
		}
		body, _ := json.Marshal(manifest)
		_, err = c.kubectl(ctx, body, append(scope, "create", "-f", "-", "-o", "name")...)
		return err
	}
	return c.updateMCMIngress(ctx, raw, chartIngress, host, paths)
}

func (c cluster) updateMCMIngress(ctx context.Context, raw []byte, name, host string, paths []mcmHTTPPath) error {
	var ingress struct {
		Metadata struct {
			ResourceVersion string
			Annotations     map[string]string
			Labels          map[string]string
		}
		Spec struct {
			IngressClassName string
			Rules            []struct {
				Host string
				HTTP struct{ Paths []json.RawMessage }
			}
		}
	}
	if err := json.Unmarshal(raw, &ingress); err != nil {
		return err
	}
	if ingress.Spec.IngressClassName != "traefik" {
		return fmt.Errorf("ingress %s uses a different ingress class; review its routing before continuing", name)
	}
	if (name == managedMCMIngress && ingress.Metadata.Labels["app.kubernetes.io/managed-by"] != "Rasul") ||
		(name != managedMCMIngress && (ingress.Metadata.Annotations["meta.helm.sh/release-name"] != mcmRelease ||
			ingress.Metadata.Annotations["meta.helm.sh/release-namespace"] != mcmNamespace)) {
		return fmt.Errorf("ingress %s belongs to a different deployment", name)
	}
	for index, rule := range ingress.Spec.Rules {
		if rule.Host != host {
			continue
		}
		// Patch only the known rule and leave TLS, middleware and other hosts intact.
		newPaths, err := mergeMCMPaths(rule.HTTP.Paths, paths)
		if err != nil {
			return err
		}
		patch, _ := json.Marshal([]any{
			map[string]any{"op": "test", "path": "/metadata/resourceVersion", "value": ingress.Metadata.ResourceVersion},
			map[string]any{"op": "replace", "path": fmt.Sprintf("/spec/rules/%d/http/paths", index), "value": newPaths},
		})
		_, err = c.kubectl(ctx, nil, "--namespace", mcmNamespace, "patch", "ingress", name, "--type", "json", "--patch", string(patch))
		return err
	}
	if name == managedMCMIngress && len(ingress.Spec.Rules) == 1 {
		newPaths, err := mergeMCMPaths(ingress.Spec.Rules[0].HTTP.Paths, paths)
		if err != nil {
			return err
		}
		patch, _ := json.Marshal([]any{
			map[string]any{"op": "test", "path": "/metadata/resourceVersion", "value": ingress.Metadata.ResourceVersion},
			map[string]any{"op": "replace", "path": "/spec/rules/0/host", "value": host},
			map[string]any{"op": "replace", "path": "/spec/rules/0/http/paths", "value": newPaths},
		})
		_, err = c.kubectl(ctx, nil, "--namespace", mcmNamespace, "patch", "ingress", name, "--type", "json", "--patch", string(patch))
		return err
	}
	return fmt.Errorf("ingress %s has no rule for %s; use its existing hostname or review its Helm values", name, host)
}

func mergeMCMPaths(existing []json.RawMessage, replacements []mcmHTTPPath) ([]any, error) {
	merged := make([]any, 0, len(existing)+len(replacements))
	for _, path := range existing {
		var info struct{ Path string }
		if err := json.Unmarshal(path, &info); err != nil {
			return nil, err
		}
		if info.Path != "/api" && info.Path != "/api/" && info.Path != "/" {
			merged = append(merged, path)
		}
	}
	for _, replacement := range replacements {
		merged = append(merged, replacement)
	}
	return merged, nil
}

func verifyMCMForward(ctx context.Context, address string) error {
	return verifyBrowserRoute(ctx, address, "/api/dfsps", "Connection Manager API", mcmAPIResponse)
}

func verifyBrowserRoute(ctx context.Context, address, path, label string, verify func(*http.Response) bool) error {
	u, err := url.Parse(address)
	if err != nil {
		return err
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var detail string
	for {
		req, err := http.NewRequestWithContext(wait, http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		if err != nil {
			return err
		}
		req.Host = u.Hostname()
		resp, err := client.Do(req)
		if err == nil {
			kind := resp.Header.Get("Content-Type")
			valid := verify(resp)
			resp.Body.Close()
			if valid {
				return nil
			}
			detail = fmt.Sprintf("HTTP %d %s", resp.StatusCode, kind)
		} else {
			detail = err.Error()
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%s did not return the expected response through Traefik (%s); check the ingress and workloads", label, detail)
		case <-time.After(time.Second):
		}
	}
}

func mcmAPIResponse(resp *http.Response) bool {
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return false
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return true
	}
	if resp.StatusCode != http.StatusOK {
		return false
	}
	first, err := json.NewDecoder(io.LimitReader(resp.Body, 1024)).Token()
	return err == nil && first == json.Delim('[')
}
