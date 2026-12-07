package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestDFSPTestingDoesNotResubmitUnknownTransfer(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000012"
	ctx := context.Background()
	d := &dashboard{environmentFile: filepath.Join(t.TempDir(), "environment.json")}
	run := &dfspTestRun{ID: id, Payer: "mtn", Payee: "orange", Currency: "LRD", Amount: "1",
		Status: "QUOTED", ExpiresAt: time.Now().Add(time.Minute)}
	if err := d.saveDFSPTestRun(run); err != nil {
		t.Fatal(err)
	}
	var calls int
	d.cluster.run = func(_ context.Context, input []byte, _ string, _ ...string) ([]byte, error) {
		var request struct{ Method, Path string }
		if err := json.Unmarshal(input, &request); err != nil {
			t.Fatal(err)
		}
		switch request.Path {
		case "/participants/mtn/accounts":
			return []byte(`{"status":200,"body":[{"id":1,"ledgerAccountType":"POSITION","currency":"LRD","isActive":1,"value":0},{"id":2,"ledgerAccountType":"SETTLEMENT","currency":"LRD","isActive":1,"value":-10}]}`), nil
		case "/participants/mtn/limits":
			return []byte(`{"status":200,"body":[{"currency":"LRD","limit":{"type":"NET_DEBIT_CAP","value":10}}]}`), nil
		case "/transfers/" + id:
			if request.Method == "PUT" {
				calls++
				return nil, errors.New("connection closed after submission")
			}
			return []byte(`{"status":200,"body":{"transferId":"` + id + `","fulfil":{"body":{"transferState":"COMMITTED"}}}}`), nil
		default:
			t.Fatalf("unexpected path %q", request.Path)
			return nil, nil
		}
	}
	client := dfspTestClient{d.cluster, &dfspTestResult{}}
	req := dfspTestRequest{Action: "confirm", RunID: id, Confirmed: true}
	if err := d.finishDFSPTest(ctx, req, client); err == nil {
		t.Fatal("expected the confirmation response to be lost")
	}
	if err := d.finishDFSPTest(ctx, req, client); err == nil || calls != 1 {
		t.Fatalf("confirmation was eligible for replay: calls %d, err %v", calls, err)
	}
	req.Action = "transfer-status"
	if err := d.finishDFSPTest(ctx, req, client); err != nil || client.result.Run.Status != "COMMITTED" || calls != 1 {
		t.Fatalf("status check failed to reconcile the single transfer: calls %d, err %v", calls, err)
	}
}

func TestDFSPTestingValidatesPairAndSyntheticNumbers(t *testing.T) {
	req := dfspTestRequest{Action: "quote", Payer: "mtn", Payee: "orange", Currency: "LRD",
		PayerPhone: "12025550141", PayeePhone: "12025550142", Amount: "1"}
	if !req.valid() {
		t.Fatal("valid sandbox quote rejected")
	}
	req.PayeePhone = "231777123456"
	if req.valid() {
		t.Fatal("the sandbox quote accepted a number outside the reserved range")
	}
}

func TestDFSPTestingUnknownPartyRequiresTheMojaloopError(t *testing.T) {
	tests := []struct {
		name, response string
		pass           bool
	}{
		{"unregistered party", `{"status":404,"body":{"errorInformation":{"errorCode":"3204"}}}`, true},
		{"unknown route", `{"status":404,"body":{"errorInformation":{"errorCode":"3002"}}}`, false},
		{"registered customer", `{"status":200,"body":{"party":{"body":{"partyIdInfo":{"fspId":"orange"}}}}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := cluster{run: func(_ context.Context, data []byte, _ string, _ ...string) ([]byte, error) {
				var request struct{ Method, Path string }
				if err := json.Unmarshal(data, &request); err != nil || request.Method != "GET" || request.Path != "/parties/MSISDN/12025550199" {
					t.Fatalf("unexpected request: %s", data)
				}
				return []byte(tt.response), nil
			}}
			result := dfspTestResult{}
			client := dfspTestClient{target, &result}
			if err := client.unknownTestParty(context.Background(), dfspTestRequest{Payer: "mtn", UnknownPhone: "12025550199"}); (err == nil) != tt.pass {
				t.Fatalf("got %v, expected success %v", err, tt.pass)
			}
			if len(result.Trace) != 1 {
				t.Fatalf("expected the API response in the trace: %+v", result.Trace)
			}
		})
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

func TestDFSPTestingHistoryShowsCommittedAndExpiredRuns(t *testing.T) {
	d := &dashboard{environmentFile: filepath.Join(t.TempDir(), "environment.json")}
	for _, status := range []string{"QUOTED", "COMMITTED"} {
		id, err := testID()
		if err != nil {
			t.Fatal(err)
		}
		run := &dfspTestRun{ID: id, Payer: "mtn", Payee: "orange", Currency: "LRD", Amount: "1",
			Status: status, ExpiresAt: time.Now().Add(-time.Minute)}
		if err := d.saveDFSPTestRun(run); err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/api/dfsp-testing/runs", nil)
	response := httptest.NewRecorder()
	d.dfspTestingRuns(response, request)
	var runs []dfspTestRun
	if err := json.Unmarshal(response.Body.Bytes(), &runs); err != nil || len(runs) != 2 || runs[0].Status != "COMMITTED" || runs[1].Status != "EXPIRED" {
		t.Fatalf("unexpected test history: %s", response.Body)
	}
}
