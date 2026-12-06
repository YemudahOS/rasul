package mojaloop

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPortForwardLifecycle(t *testing.T) {
	type attempt struct {
		target forwardTarget
		ready  func()
		fail   chan error
	}
	starts := make(chan attempt, 2)
	manager := newForwardManager(context.Background(), func(ctx context.Context, target forwardTarget, ready func()) error {
		next := attempt{target, ready, make(chan error, 1)}
		starts <- next
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-next.fail:
			return err
		}
	})
	t.Cleanup(manager.close)

	change := func(id, action, want string) {
		t.Helper()
		status, ok := manager.set(id, action)
		if !ok || status.State != want {
			t.Fatalf("%s %s: got %q, want %q", action, id, status.State, want)
		}
	}
	next := func(want forwardTarget) attempt {
		t.Helper()
		select {
		case run := <-starts:
			if run.target != want {
				t.Fatalf("got target %+v, want %+v", run.target, want)
			}
			return run
		case <-time.After(time.Second):
			t.Fatal("port-forward did not start")
			return attempt{}
		}
	}
	state := func(index int, want string) forwardStatus {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			status := manager.statuses()[index]
			if status.State == want {
				return status
			}
			if time.Now().After(deadline) {
				t.Fatalf("got state %q, want %q", status.State, want)
			}
			time.Sleep(time.Millisecond)
		}
	}

	change("toolkit", "start", "starting")
	toolkit := next(forwardTarget{"toolkit", "kube-system", "traefik", "8080:80"})
	change("toolkit", "start", "starting")
	toolkit.ready()
	state(0, "running")
	change("mcm", "start", "starting")
	mcm := next(forwardTarget{"mcm", "mcm-test", "mcm-operator", "8181:8080"})
	mcm.fail <- errors.New("port is already in use")
	if got := state(1, "failed").Error; got != "port is already in use" {
		t.Fatalf("unexpected error: %s", got)
	}
	state(0, "running")
	change("toolkit", "stop", "stopping")
	state(0, "stopped")
	change("mcm", "start", "starting")
	mcm = next(forwardTarget{"mcm", "mcm-test", "mcm-operator", "8181:8080"})
	change("mcm", "stop", "stopping")
	mcm.ready()
	state(1, "stopped")
}

func TestForwardOutputSignalsReadinessOnce(t *testing.T) {
	calls := 0
	output := forwardOutput{prefix: "Forwarding from 127.0.0.1:8080 -> ", ready: func() { calls++ }}
	_, _ = output.Write([]byte("Forwarding from 127.0."))
	_, _ = output.Write([]byte("0.1:8080 -> 8000\n"))
	_, _ = output.Write([]byte(strings.Repeat("Handling connection\n", 2000)))
	if calls != 1 || len(output.tail) > 1200 {
		t.Fatalf("got %d ready calls and %d bytes retained", calls, len(output.tail))
	}
}

func TestPortForwardRejectsUnexpectedRequests(t *testing.T) {
	const password = "sandbox-operator-password"
	handler := newDashboard(context.Background(), cluster{}, password).routes()
	for _, tc := range []struct {
		name, id, origin, body string
		want                   int
	}{
		{"cross origin", "toolkit", "https://example.com", `{"action":"start"}`, http.StatusForbidden},
		{"unknown target", "custom", "http://localhost:9080", `{"action":"start"}`, http.StatusBadRequest},
		{"unknown action", "toolkit", "http://localhost:9080", `{"action":"restart"}`, http.StatusBadRequest},
		{"custom address", "toolkit", "http://localhost:9080", `{"action":"start","address":"0.0.0.0"}`, http.StatusBadRequest},
		{"valid stop", "mcm", "http://localhost:9080", `{"action":"stop"}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://localhost:9080/api/forwards/"+tc.id, strings.NewReader(tc.body))
			request.SetBasicAuth("operator", password)
			request.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request)
			if w.Code != tc.want {
				t.Fatalf("got HTTP %d, want %d", w.Code, tc.want)
			}
		})
	}
}
