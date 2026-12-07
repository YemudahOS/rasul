package mojaloop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestDFSPInventory(t *testing.T) {
	ctx := context.Background()
	for _, ledgerAvailable := range []bool{true, false} {
		c := cluster{namespace: "mojaloop", switchRelease: "switch"}
		c.run = func(_ context.Context, _ []byte, program string, args ...string) ([]byte, error) {
			if program != "kubectl" {
				return nil, errors.New("unexpected command")
			}
			if slices.Contains(args, c.participantsPath()) {
				if !ledgerAvailable {
					return nil, errors.New("ledger unavailable")
				}
				return []byte(`[
					{"name":"simfsp","isActive":1},{"name":"Hub","isActive":1},
					{"name":"realbank","isActive":0},{"name":"aFsp","isActive":1},
					{"name":"simfsp","isActive":1}
				]`), nil
			}
			if slices.Contains(args, "namespaces") && slices.Contains(args, managedLabel) {
				return []byte(`{"items":[{"metadata":{"name":"dfsp-simfsp","labels":{"rasul.mojaloop.io/dfsp":"simfsp"}},"status":{"phase":"Active"}}]}`), nil
			}
			if !slices.Contains(args, "deployments,statefulsets") || !slices.Contains(args, "--all-namespaces") {
				return nil, errors.New("unexpected workload scope")
			}
			return []byte(`{"items":[
				{"metadata":{"name":"dfsp-sim-simfsp-scheme-adapter","namespace":"dfsp-smoke","labels":{
					"helm.sh/chart":"mojaloop-simulator-15.2.0","app.kubernetes.io/instance":"dfsp"
				}},"spec":{"replicas":1,"template":{"spec":{"containers":[
					{"image":"mojaloop/sdk-scheme-adapter:v23.4.0","env":[
						{"name":"DFSP_ID","value":"simfsp"},
						{"name":"BACKEND_ENDPOINT","value":"dfsp-sim-simfsp-backend:3000"}
					]}
				]}}},"status":{"readyReplicas":1}},
				{"metadata":{"name":"dfsp-sim-simfsp-scheme-adapter","namespace":"dfsp-simfsp","labels":{
					"helm.sh/chart":"mojaloop-simulator-15.2.0","app.kubernetes.io/instance":"dfsp"
				}},"spec":{"template":{"spec":{"containers":[
					{"image":"mojaloop/sdk-scheme-adapter:v23.4.0","env":[
						{"name":"DFSP_ID","value":"simfsp"},
						{"name":"BACKEND_ENDPOINT","value":"dfsp-sim-simfsp-backend:3000"}
					]}
				]}}}},
				{"metadata":{"name":"bank-adapter","namespace":"bank","labels":{
					"rasul.mojaloop.io/backend":"real","rasul.mojaloop.io/dfsp":"realbank"
				}},"spec":{"replicas":2},"status":{"readyReplicas":1}},
				{"metadata":{"name":"custom-adapter","namespace":"misc"},"spec":{"template":{"spec":{"containers":[
					{"image":"registry.example:5000/mojaloop/sdk-scheme-adapter@sha256:deadbeef","env":[
						{"name":"DFSP_ID","value":"customfsp"},
						{"name":"BACKEND_ENDPOINT","value":"http://private-wallet.example:3000"}
					]}
				]}}}},
				{"metadata":{"name":"other","namespace":"default"},"spec":{"template":{"spec":{"containers":[
					{"image":"unrelated/image","env":[{"name":"DFSP_ID","value":"ignored"}]}
				]}}}}
			]}`), nil
		}
		handler := newDashboard(ctx, c, "sandbox-operator-password").routes()
		request := httptest.NewRequest(http.MethodGet, "http://localhost:9080/api/dfsps", nil)
		request.SetBasicAuth("operator", "sandbox-operator-password")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var result struct {
			Participants     []dfspParticipant
			Adapters         []dfspAdapter
			ParticipantError string
			AdapterError     string
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
			t.Fatalf("unexpected inventory response: %d %s", response.Code, response.Body)
		}
		if ledgerAvailable {
			want := []dfspParticipant{
				{ID: "aFsp", Active: true}, {ID: "realbank", Real: true}, {ID: "simfsp", Active: true, Deployable: true},
			}
			if !slices.Equal(result.Participants, want) || result.ParticipantError != "" {
				t.Fatalf("unexpected participants: %+v", result)
			}
		} else if result.ParticipantError == "" || len(result.Participants) != 0 {
			t.Fatalf("ledger failure wasn't reported: %+v", result)
		}
		want := []dfspAdapter{
			{"customfsp", "unknown", "custom-adapter", "misc", 0, 1, false},
			{"realbank", "real", "bank-adapter", "bank", 1, 2, false},
			{"simfsp", "simulator", "dfsp-sim-simfsp-scheme-adapter", "dfsp-simfsp", 0, 1, true},
			{"simfsp", "simulator", "dfsp-sim-simfsp-scheme-adapter", "dfsp-smoke", 1, 1, false},
		}
		if !slices.Equal(result.Adapters, want) || result.AdapterError != "" {
			t.Fatalf("unexpected adapters: %+v", result)
		}
	}
}
