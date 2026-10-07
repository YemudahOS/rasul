package platform

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestSSHRejectsUnconfiguredManager(t *testing.T) {
	_, err := (SSH{Config{Manager: "deploy@manager.example.com"}}).Run(context.Background(), "docker", "info")
	if err == nil || !strings.Contains(err.Error(), "Swarm manager is not configured") {
		t.Fatal("expected actionable setup error")
	}
}

func TestSSHRejectsMissingCredential(t *testing.T) {
	_, err := (SSH{Config{Manager: "deploy@manager.test", Identity: filepath.Join(t.TempDir(), "missing")}}).Run(context.Background(), "docker", "info")
	if err == nil || !strings.Contains(err.Error(), "SSH identity file is missing or unreadable") {
		t.Fatal("expected credential error")
	}
}
