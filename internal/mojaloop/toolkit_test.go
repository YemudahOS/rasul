package mojaloop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestApplyToolkitURLRetriesFrontendOnly(t *testing.T) {
	const url = "https://toolkit.example.com"
	const deployment = "custom-switch-ml-testing-toolkit-frontend"
	var configURL = "http://testing-toolkit.local"
	var revision = "100"
	var rolloutMarker string
	configWrites, rolloutWrites, waits := 0, 0, 0
	config := func() []byte {
		return []byte(fmt.Sprintf(`{"metadata":{"resourceVersion":%q},"data":{"API_BASE_URL":%q}}`, revision, configURL))
	}
	c := cluster{namespace: "custom-hub", switchRelease: "custom-switch", toolkitURL: url}
	c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		if program != "kubectl" || !strings.Contains(cmd, "--namespace custom-hub") {
			t.Fatalf("unexpected command: %s %s", program, cmd)
		}
		switch {
		case strings.Contains(cmd, "get deployment "+deployment):
			return []byte(fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"%s":%q}}}}}`, toolkitURLAnnotation, rolloutMarker)), nil
		case strings.Contains(cmd, "get configmap "+deployment+"-config"):
			return config(), nil
		case strings.Contains(cmd, "patch configmap "+deployment+"-config"):
			configWrites++
			if !strings.Contains(cmd, `"API_BASE_URL":"`+url+`"`) {
				t.Fatalf("unexpected ConfigMap patch: %s", cmd)
			}
			configURL, revision = url, "101"
			return config(), nil
		case strings.Contains(cmd, "patch deployment "+deployment):
			rolloutWrites++
			if !strings.Contains(cmd, url+"@101") {
				t.Fatalf("unexpected rollout marker: %s", cmd)
			}
			if rolloutWrites == 1 {
				return nil, errors.New("temporary API error")
			}
			rolloutMarker = url + "@101"
		case strings.Contains(cmd, "rollout status deployment/"+deployment):
			waits++
		default:
			t.Fatalf("unexpected command: %s", cmd)
		}
		return nil, nil
	}
	apply := func() error { return c.applyToolkitURL(context.Background(), func(string) {}) }
	if err := apply(); err == nil {
		t.Fatal("expected the first rollout patch to fail")
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if configWrites != 1 || rolloutWrites != 2 || waits != 2 {
		t.Fatalf("ConfigMap writes=%d; rollout attempts=%d; rollout checks=%d", configWrites, rolloutWrites, waits)
	}
}
