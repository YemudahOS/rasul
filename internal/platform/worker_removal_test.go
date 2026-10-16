package platform

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWorkerRemovalAuthorizationAndGuards(t *testing.T) {
	for _, tc := range []struct {
		name, role, state, tasks string
		assigned, auth, confirm  bool
		code                     int
	}{
		{"unauthorized", "worker", "down", "", false, false, true, 401},
		{"confirmation required", "worker", "down", "", false, true, false, 400},
		{"manager protected", "manager", "down", "", false, true, true, 409},
		{"assigned protected", "worker", "down", "", true, true, true, 409},
		{"scheduled tasks protected", "worker", "down", "task-1", false, true, true, 409},
		{"ready needs SSH", "worker", "ready", "", false, true, true, 400},
		{"down removal", "worker", "down", "", false, true, true, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := dashboardAPI(t)
			var err error
			a.Workers, err = openWorkers(a.Config, filepath.Join(t.TempDir(), "workers.json"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.assigned {
				a.Workers.placements["demo"] = "worker-one"
			}
			removed := false
			calls := 0
			a.Swarm.Runner = functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
				calls++
				switch strings.Join(args, " ") {
				case "docker node ls -q":
					return []byte("node-1"), nil
				case "docker node inspect node-1":
					return []byte(fmt.Sprintf(`[{"ID":"node-1","Description":{"Hostname":"worker-one"},"Spec":{"Role":%q,"Availability":"active"},"Status":{"State":%q}}]`, tc.role, tc.state)), nil
				case "docker node ps --filter desired-state=running --format {{json .}} node-1":
					return []byte(tc.tasks), nil
				case "docker node rm node-1":
					removed = true
					return nil, nil
				default:
					t.Fatal("unexpected command", args)
					return nil, nil
				}
			})
			r := httptest.NewRequest("DELETE", "/api/v1/workers/node-1", strings.NewReader(fmt.Sprintf(`{"confirm":%t}`, tc.confirm)))
			if tc.auth {
				r.Header.Set("Authorization", "Bearer "+a.Token)
			}
			w := httptest.NewRecorder()
			a.Handler().ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
			if removed != (tc.code == 204) {
				t.Fatal("unexpected node removal")
			}
			if (!tc.auth || !tc.confirm) && calls != 0 {
				t.Fatal("unconfirmed request reached Docker")
			}
		})
	}
}

func TestLeaveWorkerVerifiesIdentityAndNeverForces(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		leave        bool
	}{
		{"correct worker", `{"NodeID":"node-1","LocalNodeState":"active","ControlAvailable":false}`, true},
		{"other server", `{"NodeID":"node-2","LocalNodeState":"active","ControlAvailable":false}`, false},
		{"manager", `{"NodeID":"node-1","LocalNodeState":"active","ControlAvailable":true}`, false},
		{"partial join", `{"NodeID":"node-1","LocalNodeState":"error"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := false
			runner := functionRunner(func(_ context.Context, args ...string) ([]byte, error) {
				if slices.Contains(args, "--force") {
					t.Fatal("forced worker leave")
				}
				if slices.Equal(args, []string{"docker", "swarm", "leave"}) {
					left = true
					return nil, nil
				}
				return []byte(tc.status), nil
			})
			err := leaveWorker(context.Background(), runner, "node-1")
			if left != tc.leave || (err == nil) != tc.leave {
				t.Fatal("unexpected worker leave", left, err)
			}
		})
	}
}
