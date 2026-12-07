package mojaloop

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMCMValuesCanAppearAfterDashboardStarts(t *testing.T) {
	d := newDashboard(context.Background(), cluster{}, "sandbox-operator-password")
	d.mcmValues = filepath.Join(t.TempDir(), "mcm-values.yaml")
	if _, err := d.mcmValuesPath(); err == nil {
		t.Fatal("accepted a missing MCM values file")
	}
	if err := os.WriteFile(d.mcmValues, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if path, err := d.mcmValuesPath(); err != nil || path != d.mcmValues {
		t.Fatalf("could not detect the newly created values file: %s, %v", path, err)
	}
}

func TestMCMOnboardingCompatibilityMountsOnlyForPinnedImage(t *testing.T) {
	source := []byte("      containers:\n        - name: connection-manager-api\n          volumeMounts:\n          - name: existing\n            mountPath: /existing\n      volumes:\n        - name: existing\n          emptyDir: {}\n")
	got, err := addMCMOnboardingCompatibility(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{
		`(eq .Values.api.image.version "v3.1.2")`,
		"initContainers:", "Object.keys(ipsBundle).length", "subPath: DfspOnboardService.js",
		"mountPath: /existing", "emptyDir: {sizeLimit: 1Mi}",
	} {
		if !bytes.Contains(got, []byte(entry)) {
			t.Errorf("missing %q in the patched API template", entry)
		}
	}
	if _, err := addMCMOnboardingCompatibility([]byte("unexpected deployment template")); err == nil {
		t.Fatal("accepted an unknown API deployment template")
	}
}

func TestPrivateMCMService(t *testing.T) {
	source := []byte("spec:\n  type: \"NodePort\"\n  ports:\n      nodePort: {{ .ports.nodePort }}\n      targetPort: 8080\n")
	want := "spec:\n  type: ClusterIP\n  ports:\n      targetPort: 8080\n"
	got, err := privateMCMService(source)
	if err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := privateMCMService([]byte(want)); err == nil {
		t.Fatal("accepted an unexpected chart template")
	}
}

func TestMCMMetricsPortAndFailedReleaseRetry(t *testing.T) {
	raw := []byte("    - name: http\n      port: {{ .ports.metricsServerPort }}\n")
	patched, err := distinctMCMMetricsPort(raw)
	if err != nil || !strings.Contains(string(patched), `ternary "http-metrics" "metrics"`) {
		t.Fatalf("unexpected MCM metrics port template: %s, %v", patched, err)
	}
	if _, err := distinctMCMMetricsPort([]byte("unexpected")); err == nil {
		t.Fatal("accepted an unexpected metrics port template")
	}
	for _, tc := range []struct {
		status, chart, want string
		wantError           bool
	}{
		{"failed", "connection-manager-17.2.0", "upgrade", false},
		{"deployed", "connection-manager-17.2.0", "", false},
		{"failed", "connection-manager-16.0.0", "", true},
		{"failed", "unrelated-17.2.0", "", true},
		{"pending-install", "connection-manager-17.2.0", "", true},
	} {
		got, err := mcmReleaseAction([]release{{Name: mcmRelease, Status: tc.status, Chart: tc.chart}})
		if got != tc.want || (err != nil) != tc.wantError {
			t.Errorf("%s %s: got %q, %v", tc.status, tc.chart, got, err)
		}
	}
}

func TestMCMUIAuthFlagMatchesFrontendContract(t *testing.T) {
	raw := []byte("            - name: AUTH_ENABLED\n              value: {{ .enabled | quote }}\n")
	patched, err := mcmUIAuthFlag(raw)
	if err != nil || !strings.Contains(string(patched), `printf "%v" .enabled | upper | quote`) {
		t.Fatalf("unexpected auth flag template: %s, %v", patched, err)
	}
	if _, err := mcmUIAuthFlag([]byte("unexpected")); err == nil {
		t.Fatal("accepted a UI template without the pinned auth flag")
	}
}

func TestMCMCertificateValidationUIUsesPinnedBundle(t *testing.T) {
	source := []byte("      containers:\n        - name: connection-manager-ui\n      hostname: connection-manager-ui\n")
	got, err := addMCMCertificateValidationUI(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{
		`(eq .Values.ui.image.version "v1.10.0")`,
		"disabled:!o||s===Ss.VALID",
		"validationState!==Ss.VALID",
		"/app/server/build/index.html",
		"/app/server/build/static/js",
	} {
		if !bytes.Contains(got, []byte(marker)) {
			t.Errorf("missing %q in the patched UI template", marker)
		}
	}
	if _, err := addMCMCertificateValidationUI([]byte("unexpected")); err == nil {
		t.Fatal("accepted an unknown UI deployment template")
	}
}

func TestBrowserServicesAndMCMInstallState(t *testing.T) {
	const password = "sandbox-operator-password"
	c := cluster{namespace: "mojaloop", switchRelease: "switch"}
	c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
		if program != "kubectl" {
			return nil, fmt.Errorf("unexpected command %s", program)
		}
		if slices.Contains(args, "switch-ml-testing-toolkit-frontend") && slices.Contains(args, "switch-ml-testing-toolkit-backend") {
			return []byte("service/switch-ml-testing-toolkit-frontend\nservice/switch-ml-testing-toolkit-backend\n"), nil
		}
		if slices.Contains(args, mcmLegacySvc) && slices.Contains(args, mcmNamespace) {
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected service lookup %v", args)
	}
	d := newDashboard(context.Background(), c, password)
	handler := d.routes()
	base := "http://localhost:9080"
	r := httptest.NewRequest(http.MethodGet, base+"/api/browser-services", nil)
	r.SetBasicAuth("operator", password)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"toolkit":"installed","mcm":"missing"`) {
		t.Fatalf("unexpected status response: %d %s", w.Code, w.Body)
	}
	r = httptest.NewRequest(http.MethodPost, base+"/api/mcm/install", strings.NewReader("{}"))
	r.SetBasicAuth("operator", password)
	r.Header.Set("Origin", base)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("install request without configured values returned %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, base+"/api/mcm/install", strings.NewReader(`{"values":"  "}`))
	r.Header.Set("Origin", base)
	r.SetBasicAuth("operator", password)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("install request with blank browser values returned %d", w.Code)
	}
}
