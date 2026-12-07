package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTTKCollectionCreatesTwoBoundOneUseScenarios(t *testing.T) {
	target := cluster{namespace: "mojaloop"}
	var lookups int
	target.run = func(_ context.Context, input []byte, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "deployments,statefulsets") {
			var workloads []adapterWorkload
			for _, id := range []string{"mtn", "orange"} {
				var workload adapterWorkload
				workload.Metadata.Namespace, workload.Metadata.Name = "dfsp-"+id, "dfsp-sim-"+id+"-scheme-adapter"
				workload.Metadata.Labels = map[string]string{"app.kubernetes.io/instance": dfspRelease,
					"helm.sh/chart": simulatorChart + "-15.2.0", adapterBackendLabel: "simulator", managedLabel: id}
				workload.Status.ReadyReplicas = 1
				body, _ := json.Marshal(map[string]any{"metadata": workload.Metadata, "status": workload.Status,
					"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]string{{"name": "scheme-adapter", "image": "mojaloop/sdk-scheme-adapter:v23.4.0"}}}}}})
				if err := json.Unmarshal(body, &workload); err != nil {
					t.Fatal(err)
				}
				workloads = append(workloads, workload)
			}
			return json.Marshal(map[string]any{"items": workloads})
		}
		if slices.Contains(args, "namespaces") {
			return []byte(`{"items":[{"metadata":{"name":"dfsp-mtn","labels":{"rasul.mojaloop.io/dfsp":"mtn"}},"status":{"phase":"Active"}},{"metadata":{"name":"dfsp-orange","labels":{"rasul.mojaloop.io/dfsp":"orange"}},"status":{"phase":"Active"}}]}`), nil
		}
		var req struct{ Method, Path string }
		if err := json.Unmarshal(input, &req); err != nil || req.Method != "GET" || req.Path != "/parties/MSISDN/12025550142" {
			t.Fatalf("unexpected scenario API request %s", input)
		}
		lookups++
		return []byte(`{"status":404,"body":{"error":"fixture missing"}}`), nil
	}
	d := newDashboard(context.Background(), target, "test-operator-password")
	d.environmentFile = filepath.Join(t.TempDir(), "environment.json")
	d.publicOrigin = publicOrigin{url: "https://rasul.example.com", host: "rasul.example.com"}
	handler := d.routes()
	export := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/dfsp-testing/collections", strings.NewReader(`{"payer":"mtn","payee":"orange","currency":"LRD","payerPhone":"12025550141","payeePhone":"12025550142","amount":"1","bothDirections":true}`))
	export.SetBasicAuth("operator", "test-operator-password")
	export.Header.Set("Origin", "http://localhost:9080")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, export)
	var collection ttkCollection
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &collection) != nil || len(collection.TestCases) != 2 || lookups != 0 {
		t.Fatalf("export did not create two independent scenarios without executing them: HTTP %d", response.Code)
	}
	if collection.TestCases[0].Name != "mtn to orange - 1 LRD" || collection.TestCases[1].Name != "orange to mtn - 1 LRD" {
		t.Fatal("the collection did not preserve both transfer directions")
	}
	first := collection.TestCases[0].Requests[0]
	if first["url"] != "https://rasul.example.com"+ttkScenarioBase {
		t.Fatal("export did not target the protected Rasul scenario route")
	}
	auth := first["headers"].(map[string]any)["Authorization"].(string)
	for i, expected := range []int{http.StatusUnauthorized, http.StatusOK, http.StatusGone} {
		req := httptest.NewRequest(http.MethodPost, "https://rasul.example.com"+ttkScenarioPath, strings.NewReader(`[]`))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-Proto", "https")
		if i > 0 {
			req.Header.Set("Authorization", auth)
		}
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		if result.Code != expected {
			t.Fatalf("scenario call %d returned %d, expected %d: %s", i+1, result.Code, expected, result.Body)
		}
	}
	if lookups != 1 {
		t.Fatalf("expected precisely one look-up attempt, got %d", lookups)
	}
}
