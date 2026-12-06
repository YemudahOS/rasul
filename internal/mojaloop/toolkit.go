package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

const toolkitURLAnnotation = "rasul.mojaloop.io/toolkit-api-url"

func toolkitValues(url string) []byte {
	quotedURL, _ := json.Marshal(url)
	return []byte(fmt.Sprintf("ml-testing-toolkit:\n  ml-testing-toolkit-frontend:\n    config:\n      API_BASE_URL: %s\n", quotedURL))
}

func (d *dashboard) configureToolkit(w http.ResponseWriter, r *http.Request) {
	if !decodeRequest(w, r, &struct{}{}) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Toolkit configuration request"})
		return
	}
	target := d.configuredCluster()
	if target.toolkitURL == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "start Rasul with -toolkit-url to set the Testing Toolkit HTTPS address"})
		return
	}
	d.startOperation(w, "configure-toolkit", "", "Checking the Testing Toolkit frontend", target.applyToolkitURL)
}

func (c cluster) applyToolkitURL(ctx context.Context, progress func(string)) error {
	if c.toolkitURL == "" {
		return errors.New("no Testing Toolkit HTTPS address is configured")
	}
	frontend := c.switchRelease + "-ml-testing-toolkit-frontend"
	configName := frontend + "-config"
	scope := []string{"--namespace", c.namespace}
	raw, err := c.kubectl(ctx, nil, append(scope, "get", "deployment", frontend, "-o", "json")...)
	if err != nil {
		return fmt.Errorf("read Toolkit frontend deployment: %w", err)
	}
	var deployment struct {
		Spec struct {
			Template struct {
				Metadata struct{ Annotations map[string]string }
			}
		}
	}
	if err := json.Unmarshal(raw, &deployment); err != nil {
		return fmt.Errorf("read Toolkit deployment annotations: %w", err)
	}
	current, err := c.kubectl(ctx, nil, append(scope, "get", "configmap", configName, "-o", "json")...)
	if err != nil {
		return fmt.Errorf("read Toolkit frontend ConfigMap: %w", err)
	}
	type toolkitConfig struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	var config toolkitConfig
	if err := json.Unmarshal(current, &config); err != nil {
		return fmt.Errorf("decode Toolkit frontend ConfigMap: %w", err)
	}
	if config.Data["API_BASE_URL"] != c.toolkitURL {
		progress("Updating the Toolkit frontend API address")
		patch, _ := json.Marshal(map[string]map[string]string{"data": {"API_BASE_URL": c.toolkitURL}})
		updated, err := c.kubectl(ctx, nil, append(scope, "patch", "configmap", configName, "--type", "merge", "--patch", string(patch), "-o", "json")...)
		if err != nil {
			return fmt.Errorf("update Toolkit frontend ConfigMap: %w", err)
		}
		config = toolkitConfig{}
		if err := json.Unmarshal(updated, &config); err != nil {
			return fmt.Errorf("decode updated Toolkit frontend ConfigMap: %w", err)
		}
	}
	if config.Metadata.ResourceVersion == "" || config.Data["API_BASE_URL"] != c.toolkitURL {
		return errors.New("the Toolkit frontend ConfigMap did not confirm the expected API address")
	}
	revision := c.toolkitURL + "@" + config.Metadata.ResourceVersion
	if deployment.Spec.Template.Metadata.Annotations[toolkitURLAnnotation] != revision {
		progress("Restarting the Toolkit frontend")
		quotedRevision, _ := json.Marshal(revision)
		patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"%s":%s}}}}}`, toolkitURLAnnotation, quotedRevision)
		if _, err := c.kubectl(ctx, nil, append(scope, "patch", "deployment", frontend, "--type", "merge", "--patch", patch)...); err != nil {
			return fmt.Errorf("restart Toolkit frontend: %w", err)
		}
	}
	progress("Waiting for the Toolkit frontend rollout")
	if _, err := c.kubectl(ctx, nil, append(scope, "rollout", "status", "deployment/"+frontend, "--timeout=2m", "--request-timeout=130s")...); err != nil {
		return fmt.Errorf("wait for Toolkit frontend rollout: %w", err)
	}
	progress("Testing Toolkit API address is " + c.toolkitURL)
	return nil
}
