package main

import (
	"path/filepath"
	"testing"

	"orc/internal/config"
)

func TestBootstrapConfigCanBeLoaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "orc.config.json")
	if err := bootstrapConfig(path); err != nil {
		t.Fatalf("bootstrapConfig() error = %v", err)
	}

	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() after bootstrapConfig() error = %v", err)
	}
	if cfg.Auth.Token == "" {
		t.Fatal("bootstrap config has an empty auth token")
	}
}
