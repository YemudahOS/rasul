package platform

import (
	"context"
	"strings"
	"testing"
)

func TestReadinessUsesCurrentTasksWithoutStatusFlag(t *testing.T) {
	c := testConfig()
	base := &fakeRunner{}
	runner := functionRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		for _, arg := range args {
			if arg == "--status" {
				t.Fatal("unsupported Docker flag")
			}
		}
		if strings.Contains(strings.Join(args, " "), "service ps") {
			// A running historical task must not make the replacement ready.
			return []byte("{\"DesiredState\":\"Shutdown\",\"CurrentState\":\"Running 1 minute ago\"}\n{\"DesiredState\":\"Running\",\"CurrentState\":\"Pending 1 second ago\"}"), nil
		}
		return base.Run(ctx, args...)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (Swarm{runner, c}).Ready(ctx, c.Apps[0], "v1.0.0"); err == nil {
		t.Fatal("pending replacement counted as ready")
	}
	if err := (Swarm{base, c}).Ready(context.Background(), c.Apps[0], "v1.0.0"); err != nil {
		t.Fatal("running replica not ready", err)
	}
	if _, _, err := taskCounts([]byte("invalid Docker output")); err == nil {
		t.Fatal("malformed output accepted")
	}
}
