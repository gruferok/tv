package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupIncludesCommittedWALData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orc.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE sample(value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sample(value) VALUES('committed-in-wal')`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("test did not create WAL file: %v", err)
	}

	if err := backup(path, 5); err != nil {
		t.Fatalf("backup: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(path), "backup"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("backup count = %d, want 1", len(entries))
	}
	backupPath := filepath.Join(filepath.Dir(path), "backup", entries[0].Name())
	copyDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(backupPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var value string
	if err := copyDB.QueryRow(`SELECT value FROM sample`).Scan(&value); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if value != "committed-in-wal" {
		t.Fatalf("snapshot value = %q", value)
	}
}
