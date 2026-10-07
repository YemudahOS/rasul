package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSSHOutputHelper(t *testing.T) {
	if os.Getenv("RASUL_TEST_SSH_HELPER") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "Warning: Permanently added host to the list of known hosts.")
	if os.Getenv("RASUL_TEST_SSH_FAIL") == "1" {
		fmt.Fprintln(os.Stderr, "Permission denied")
		os.Exit(1)
	}
	fmt.Fprintln(os.Stdout, `{"LocalNodeState":"active","ControlAvailable":true}`)
	os.Exit(0)
}

func TestSSHStatusExcludesWarnings(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestSSHOutputHelper$")
	cmd.Env = append(os.Environ(), "RASUL_TEST_SSH_HELPER=1")
	b, err := sshCommandOutput(cmd)
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		LocalNodeState   string
		ControlAvailable bool
	}
	if json.Unmarshal(b, &status) != nil || !status.ControlAvailable || status.LocalNodeState != "active" {
		t.Fatalf("status polluted by stderr: %q", b)
	}
}

func TestSSHFailureRetainsDiagnostic(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestSSHOutputHelper$")
	cmd.Env = append(os.Environ(), "RASUL_TEST_SSH_HELPER=1", "RASUL_TEST_SSH_FAIL=1")
	if _, err := sshCommandOutput(cmd); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatal("SSH failure diagnostic lost")
	}
}
