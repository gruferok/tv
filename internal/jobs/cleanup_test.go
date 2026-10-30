package jobs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCleanupStale — уборка удаляет только то, что старше порога: свежие файлы
// и занятые (недавно менявшиеся) каталоги должны пережить чистку.
func TestCleanupStale(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)

	oldFile := filepath.Join(dir, "old.jpg")
	newFile := filepath.Join(dir, "new.jpg")
	oldDir := filepath.Join(dir, "session-old")
	newDir := filepath.Join(dir, "session-new")
	for _, p := range []string{oldFile, newFile} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{oldDir, newDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "seg.ts"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{oldFile, oldDir, filepath.Join(oldDir, "seg.ts")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := CleanupStale(dir, 24*time.Hour)
	if err != nil {
		t.Fatalf("CleanupStale: %v", err)
	}
	if removed != 2 {
		t.Errorf("removed = %d, ожидалось 2 (старый файл и старый каталог)", removed)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Error("старый файл должен быть удалён")
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Error("старый каталог должен быть удалён целиком")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Error("свежий файл должен остаться")
	}
	if _, err := os.Stat(filepath.Join(newDir, "seg.ts")); err != nil {
		t.Error("свежий каталог с сегментами должен остаться")
	}
}

// TestCleanupStaleDisabled — ноль и отрицательный порог выключают уборку.
func TestCleanupStaleDisabled(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.jpg")
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{0, -time.Hour} {
		removed, err := CleanupStale(dir, d)
		if err != nil || removed != 0 {
			t.Errorf("CleanupStale(%v) = %d, %v; ожидалось 0, nil", d, removed, err)
		}
	}
	if _, err := os.Stat(old); err != nil {
		t.Error("при выключенной уборке файл должен остаться")
	}
}

// TestCleanupStaleMissingDir — несуществующий каталог не ошибка (нечего чистить).
func TestCleanupStaleMissingDir(t *testing.T) {
	removed, err := CleanupStale(filepath.Join(t.TempDir(), "нет"), 24*time.Hour)
	if err != nil || removed != 0 {
		t.Errorf("CleanupStale по несуществующему пути = %d, %v; ожидалось 0, nil", removed, err)
	}
}
