package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExportNativeTTKCollection(t *testing.T) {
	target := cluster{namespace: "sandbox", switchRelease: "test-switch", run: func(_ context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
		t.Fatal("export reached the cluster")
		return nil, nil
	}}
	handler := newDashboard(context.Background(), target, "test-operator-password").routes()
	for _, tc := range []struct {
		template, body string
		operations     []string
	}{
		{"party-lookup", "", []string{"/parties/{Type}/{ID}"}},
		{"quote", `,"payerPhone":"44123456789","currency":"LRD","amount":"1.00","quoteURL":"https://fspiop.example"`, []string{"/parties/{Type}/{ID}", "/quotes"}},
		{"transfer", `,"payerPhone":"44123456789","currency":"LRD","amount":"1.00"`, []string{"/parties/{Type}/{ID}", "/quotes", "/transfers"}},
	} {
		t.Run(tc.template, func(t *testing.T) {
			resp := postTTKCollection(handler, `{"template":"`+tc.template+`","payer":"testingtoolkitdfsp","payee":"orange","payeePhone":"12025550142"`+tc.body+`}`)
			var result ttkCollection
			if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &result) != nil || len(result.TestCases) != 1 {
				t.Fatalf("export returned HTTP %d: %s", resp.Code, resp.Body)
			}
			if !result.SaveReport || !result.TestCases[0].Options["breakOnError"] || strings.Contains(resp.Body.String(), "/api/dfsp-testing") {
				t.Fatalf("collection does not run independently in Toolkit: %s", resp.Body)
			}
			requests := result.TestCases[0].Requests
			if len(requests) != len(tc.operations) {
				t.Fatalf("got %d requests, want %d", len(requests), len(tc.operations))
			}
			for i, request := range requests {
				version := request["apiVersion"].(map[string]any)
				headers := request["headers"].(map[string]any)
				if request["operationPath"] != tc.operations[i] || request["ignoreCallbacks"] != false ||
					version["type"] != "fspiop" || version["asynchronous"] != true ||
					headers["FSPIOP-Source"] != "testingtoolkitdfsp" || headers["Authorization"] != nil {
					t.Fatalf("unexpected request %d: %v", i, request)
				}
			}
			if requests[0]["url"] != "http://test-switch-account-lookup-service.sandbox.svc.cluster.local" ||
				requests[0]["params"].(map[string]any)["ID"] != "12025550142" {
				t.Fatal("party lookup lost the configured Hub service or test MSISDN")
			}
			if tc.template == "quote" && requests[1]["url"] != "https://fspiop.example" {
				t.Fatal("quote did not use the configured origin")
			}
			if tc.template == "transfer" {
				body := requests[2]["body"].(map[string]any)
				if body["transferId"] != "{$prev.quote.request.body.transactionId}" ||
					body["condition"] != "{$prev.quote.callback.body.condition}" ||
					body["ilpPacket"] != "{$prev.quote.callback.body.ilpPacket}" ||
					body["expiration"] != "{$prev.quote.callback.body.expiration}" ||
					body["amount"].(map[string]any)["amount"] != "{$prev.quote.callback.body.transferAmount.amount}" ||
					!strings.Contains(resp.Body.String(), "COMMITTED") {
					t.Fatalf("transfer does not use the quote or require a committed callback: %v", requests[2])
				}
			}
		})
	}
}

func TestExportTTKCollectionRejectsInvalidInputs(t *testing.T) {
	handler := newDashboard(context.Background(), cluster{}, "test-operator-password").routes()
	for _, fields := range []string{
		`"template":"scenario","payer":"testingtoolkitdfsp"`,
		`"template":"party-lookup","payer":"orange"`,
		`"template":"party-lookup","payer":"testingtoolkitdfsp","partyURL":"https://secret@hub.example"`,
		`"template":"party-lookup","payer":"testingtoolkitdfsp","partyURL":"https://hub.example/path"`,
		`"template":"transfer","payer":"testingtoolkitdfsp","currency":"LRD","payerPhone":"44123456789","amount":"0"`,
	} {
		resp := postTTKCollection(handler, `{"payee":"orange","payeePhone":"12025550142",`+fields+`}`)
		if resp.Code != http.StatusBadRequest {
			t.Errorf("invalid collection returned HTTP %d: %s", resp.Code, resp.Body)
		}
	}
}

func postTTKCollection(handler http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/dfsp-testing/collections", strings.NewReader(body))
	req.Header.Set("Origin", "http://localhost:9080")
	req.SetBasicAuth("operator", "test-operator-password")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp
}
