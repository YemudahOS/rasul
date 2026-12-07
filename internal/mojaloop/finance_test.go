package mojaloop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFinancePortalGuardsLedgerWritesAndServesShell(t *testing.T) {
	const origin = "http://127.0.0.1:9080"
	const password = "test-operator-password"
	hits := 0
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, body []byte, _ string, args ...string) ([]byte, error) {
		hits++
		command := strings.Join(args, " ")
		if strings.Contains(command, financeShell+":80/proxy/index.html") {
			return []byte(`<script src="/api/v1/namespaces/mojaloop/services/http:` + financeShell + `:80/proxy/main.1234567890.js"></script>`), nil
		}
		if !strings.Contains(command, "replace --raw "+target.ledgerPath()+"/participants/mtn/limits -f -") ||
			!strings.Contains(string(body), "NET_DEBIT_CAP") {
			t.Fatalf("unexpected ledger command: %s %s", command, body)
		}
		return nil, nil
	}
	handler := newDashboard(context.Background(), target, password).routes()
	for _, tc := range []struct {
		method, path, from string
		signedIn           bool
		status             int
	}{
		{"GET", "/finance/positions", "", false, http.StatusUnauthorized},
		{"GET", "/finance/positions", "", true, http.StatusOK},
		{"PUT", "/finance/ledger/participants/mtn/limits", "https://external.example", true, http.StatusForbidden},
		{"PUT", "/finance/ledger/participants/mtn", origin, true, http.StatusNotFound},
		{"PUT", "/finance/ledger/participants/mtn/limits", origin, true, http.StatusOK},
	} {
		r := httptest.NewRequest(tc.method, origin+tc.path, strings.NewReader(`{"currency":"LRD","limit":{"type":"NET_DEBIT_CAP","value":10}}`))
		r.Header.Set("Origin", tc.from)
		if tc.signedIn {
			r.SetBasicAuth("operator", password)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s %s returned %d, wanted %d", tc.method, tc.path, w.Code, tc.status)
		}
		if tc.method == "GET" && tc.status == http.StatusOK && !strings.Contains(w.Body.String(), `src="/main.1234567890.js"`) {
			t.Fatal("Finance shell returned a Kubernetes service-proxy asset URL")
		}
	}
	if hits != 2 {
		t.Fatalf("made %d upstream requests, expected 2", hits)
	}
}
