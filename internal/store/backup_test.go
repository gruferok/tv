package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupContainsCommittedWALData(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "library.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Settings.Set(ctx, "snapshot-check", `"committed"`); err != nil {
		t.Fatal(err)
	}
	if err := backup(ctx, s.DB, dbPath, 5); err != nil {
		t.Fatalf("backup: %v", err)
	}

	dir := filepath.Join(filepath.Dir(dbPath), "backup")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backupPath string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".bak" {
			backupPath = filepath.Join(dir, entry.Name())
		}
	}
	if backupPath == "" {
		t.Fatal("backup file wasn't published")
	}
	backupDB, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backupDB.Close() }()
	var got string
	if err := backupDB.QueryRowContext(ctx, `SELECT value_json FROM setting WHERE key=?`, "snapshot-check").Scan(&got); err != nil {
		t.Fatalf("snapshot doesn't contain committed row: %v", err)
	}
	if got != `"committed"` {
		t.Fatalf("snapshot value = %q", got)
	}
}
