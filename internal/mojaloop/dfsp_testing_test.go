package mojaloop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardRejectsDirectTransferTests(t *testing.T) {
	const password = "test-operator-password"
	target := cluster{run: func(_ context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
		t.Fatal("the dashboard invoked a cluster command for a removed test")
		return nil, nil
	}}
	handler := newDashboard(context.Background(), target, password).routes()
	for _, action := range []string{"quote", "payment-flow", "confirm", "transfer-status", "lookup", "bulk-quote", "request-to-pay"} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/dfsp-testing",
			strings.NewReader(`{"action":"`+action+`","payer":"mtn","payee":"orange","payerPhone":"12025550141","payeePhone":"12025550142","currency":"LRD","amount":"1","confirmed":true}`))
		req.Header.Set("Origin", "http://localhost:9080")
		req.SetBasicAuth("operator", password)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "Testing Toolkit") {
			t.Errorf("%s returned HTTP %d: %s", action, res.Code, res.Body.String())
		}
	}
}

func TestDFSPTestingValidatesPairAndSyntheticNumbers(t *testing.T) {
	req := dfspTestRequest{Action: "prepare", Confirmed: true, Payer: "mtn", Payee: "orange", Currency: "LRD",
		PayerPhone: "12025550141", PayeePhone: "12025550142", Amount: "1"}
	if !req.valid() {
		t.Fatal("valid sandbox test customers rejected")
	}
	req.PayeePhone = "231777123456"
	if req.valid() {
		t.Fatal("sandbox customer setup accepted a number outside the reserved range")
	}
}

func TestDFSPTestingReusesAnExistingOracleMapping(t *testing.T) {
	var calls int
	target := cluster{namespace: "mojaloop", switchRelease: "switch"}
	target.run = func(_ context.Context, input []byte, _ string, _ ...string) ([]byte, error) {
		calls++
		var req struct{ Method, Path string }
		if err := json.Unmarshal(input, &req); err != nil || req.Method != "GET" {
			t.Fatalf("existing test fixtures caused a write: %s", input)
		}
		switch req.Path {
		case "/participants/MSISDN/12025550141":
			return []byte(`{"status":200,"body":{"partyList":[{"id":"12025550141","fspId":"mtn"}]}}`), nil
		case "/repository/parties/MSISDN/12025550141":
			return []byte(`{"status":200,"body":{"idValue":"12025550141","displayName":"Rasul test mtn"}}`), nil
		default:
			t.Fatalf("unexpected path %q", req.Path)
			return nil, nil
		}
	}
	client := dfspTestClient{target, &dfspTestResult{}}
	if err := client.prepareTestCustomer(context.Background(), "mtn", "12025550141"); err != nil || calls != 2 {
		t.Fatalf("could not reuse the test customer: calls %d, error %v", calls, err)
	}
	if err := client.prepareTestCustomer(context.Background(), "orange", "12025550141"); err == nil || calls != 3 {
		t.Fatalf("conflicting oracle mapping was not caught before accessing the other simulator: calls %d, error %v", calls, err)
	}
}
