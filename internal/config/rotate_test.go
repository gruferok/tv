package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Ротация: новый токен сохраняется, старый не теряется до записи (ревью 8, S2).
func TestRotateTokenPersists(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Path = filepath.Join(dir, "orc.config.json")
	cfg.Auth.Token = "old-token"

	cfg.Begin()
	tok, err := cfg.RotateTokenLocked()
	cfg.End()
	if err != nil {
		t.Fatalf("RotateTokenLocked: %v", err)
	}
	if tok == "" || tok == "old-token" {
		t.Fatalf("токен не сменился: %q", tok)
	}
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), tok) {
		t.Fatalf("новый токен не записан в файл")
	}
}

// При ошибке записи в памяти остаётся старый токен, а не пустой и не новый.
func TestRotateTokenRollsBackOnSaveError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Default()
	cfg.Path = filepath.Join(blocker, "orc.config.json") // каталога «blocker» нет — запись невозможна
	cfg.Auth.Token = "old-token"

	cfg.Begin()
	_, err := cfg.RotateTokenLocked()
	cfg.End()
	if err == nil {
		t.Fatal("ожидалась ошибка записи")
	}
	if cfg.Auth.Token != "old-token" {
		t.Fatalf("после ошибки токен = %q, want old-token", cfg.Auth.Token)
	}
}
