package main

import (
	"os"
	"path/filepath"
	"testing"

	"orc/internal/config"
)

func TestBootstrapConfigCanBeLoaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "orc.config.json")
	if err := bootstrapConfig(path); err != nil {
		t.Fatalf("bootstrapConfig: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("bootstrap did not persist config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load after bootstrap: %v", err)
	}
	if cfg.Auth.Token == "" {
		t.Fatal("bootstrapped config has no auth token")
	}
}
