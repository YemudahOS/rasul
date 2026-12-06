package mojaloop

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCommandStreamsOutputBeforeItFinishes(t *testing.T) {
	if len(os.Args) > 0 && os.Args[len(os.Args)-1] == "log-output-fixture" {
		fmt.Fprintln(os.Stdout, "installer started")
		_, _ = io.Copy(io.Discard, os.Stdin)
		fmt.Fprint(os.Stderr, "installer warning")
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCommandStreamsOutputBeforeItFinishes$", "--", "log-output-fixture")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output := make(chan string, 2)
	done := make(chan error, 1)
	go func() {
		_, err := commandWithLogs(cmd, "fixture", func(line string) { output <- line })
		done <- err
	}()
	select {
	case got := <-output:
		if got != "installer started" {
			t.Fatalf("unexpected live output: %q", got)
		}
	case <-ctx.Done():
		t.Fatal("stdout was not streamed before the command exited")
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-output:
		if got != "installer warning" {
			t.Fatalf("unexpected stderr output: %q", got)
		}
	default:
		t.Fatal("stderr without a trailing newline was not displayed")
	}
}

func TestLogRetentionAndSensitiveCommands(t *testing.T) {
	o := operation{}
	o.appendLog("oldest log entry")
	for i := 0; i < 200; i++ {
		o.appendLog(strings.Repeat("x", 500))
	}
	o.appendLog("last log entry")
	if !o.LogTruncated || len(o.Log) > maxOperationLog ||
		strings.Contains(o.Log, "oldest log entry") || !strings.HasSuffix(o.Log, "last log entry\n") {
		t.Fatal("log did not retain its most recent output within the limit")
	}
	for _, args := range [][]string{
		{"sudo", "-n", "--", "cat", "/etc/rancher/k3s/k3s.yaml"},
		{"helm", "--kubeconfig", "config", "--kube-context", "default", "get", "values", "dfsp"},
		{"kubectl", "--kubeconfig", "config", "--context", "default", "--request-timeout=20s", "create", "-f", "-"},
	} {
		if loggableCommand(args[0], args[1:]) {
			t.Fatalf("unexpected logging for %v", args)
		}
	}
}
