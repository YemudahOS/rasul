package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStartupTokensPersist(t *testing.T) {
	t.Setenv("RASUL_API_TOKEN", "")
	t.Setenv("RASUL_WEBHOOK_TOKEN", "")
	path := filepath.Join(t.TempDir(), "private", "tokens.json")
	if err := ensureTokens(path); err != nil {
		t.Fatal(err)
	}
	api, webhook := os.Getenv("RASUL_API_TOKEN"), os.Getenv("RASUL_WEBHOOK_TOKEN")
	if len(api) != 64 || len(webhook) != 64 || api == webhook {
		t.Fatal("expected independent random tokens")
	}
	os.Setenv("RASUL_API_TOKEN", "")
	os.Setenv("RASUL_WEBHOOK_TOKEN", "")
	if err := ensureTokens(path); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("RASUL_API_TOKEN") != api || os.Getenv("RASUL_WEBHOOK_TOKEN") != webhook {
		t.Fatal("tokens changed on restart")
	}
	override := "explicit-api-token-at-least-32-characters"
	os.Setenv("RASUL_API_TOKEN", override)
	if err := ensureTokens(path); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("RASUL_API_TOKEN") != override {
		t.Fatal("environment override ignored")
	}
}

func TestStartupTokensRejectCorruption(t *testing.T) {
	t.Setenv("RASUL_API_TOKEN", "")
	t.Setenv("RASUL_WEBHOOK_TOKEN", "")
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureTokens(path); err == nil {
		t.Fatal("must not silently replace damaged credentials")
	}
}
