package platform

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type startupTokens struct {
	API     string `json:"api_token"`
	Webhook string `json:"webhook_token"`
}

func ensureTokens(path string) error {
	t := startupTokens{API: os.Getenv("RASUL_API_TOKEN"), Webhook: os.Getenv("RASUL_WEBHOOK_TOKEN")}
	b, readErr := os.ReadFile(path)
	if readErr == nil {
		var saved startupTokens
		if err := json.Unmarshal(b, &saved); err != nil {
			return fmt.Errorf("invalid token file: %w", err)
		}
		if len(saved.API) < 32 || len(saved.Webhook) < 32 {
			return fmt.Errorf("invalid persisted tokens")
		}
		if t.API == "" {
			t.API = saved.API
		}
		if t.Webhook == "" {
			t.Webhook = saved.Webhook
		}
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	for _, value := range []*string{&t.API, &t.Webhook} {
		if *value == "" {
			var entropy [32]byte
			if _, err := rand.Read(entropy[:]); err != nil {
				return err
			}
			*value = hex.EncodeToString(entropy[:])
		}
		if len(*value) < 32 {
			return fmt.Errorf("API and webhook tokens must contain at least 32 characters")
		}
	}
	if os.IsNotExist(readErr) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(b)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if err := os.Setenv("RASUL_API_TOKEN", t.API); err != nil {
		return err
	}
	return os.Setenv("RASUL_WEBHOOK_TOKEN", t.Webhook)
}
