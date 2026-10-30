package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// testDriver возвращает зарегистрированный SQLite-драйвер. В окружениях без
// реального драйвера (например, с заглушкой modernc.org/sqlite для сборки)
// тесты пропускаются, а не падают.
func testDriver(t *testing.T) string {
	t.Helper()
	for _, d := range sql.Drivers() {
		if d == "sqlite" || d == "sqlite3" {
			return d
		}
	}
	t.Skip("SQLite-драйвер не зарегистрирован")
	return ""
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	testDriver(t)
	s, err := Open(filepath.Join(t.TempDir(), "data", "library.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func backupFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".bak" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// С журналом WAL свежие записи лежат в `-wal`, поэтому побайтовая копия `.db`
// их не содержит. Бэкап обязан делаться через SQLite (VACUUM INTO), иначе
// «бэкап перед миграцией» теряет данные (ревью 2026-10-29, C08).
func TestBackupCapturesWALData(t *testing.T) {
	drv := testDriver(t)
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO setting(key, value_json) VALUES('k', '{"v":42}')`); err != nil {
		t.Fatalf("вставка: %v", err)
	}
	// Соединение не закрываем: WAL ещё не слит в основной файл.
	if err := s.backup(ctx, 5); err != nil {
		t.Fatalf("backup: %v", err)
	}
	names := backupFiles(t, filepath.Join(filepath.Dir(s.Path), "backup"))
	if len(names) != 1 {
		t.Fatalf("копий: %d, ожидалась 1 (%v)", len(names), names)
	}
	copyPath := filepath.Join(filepath.Dir(s.Path), "backup", names[0])

	db, err := sql.Open(drv, "file:"+filepath.ToSlash(copyPath)+"?mode=ro")
	if err != nil {
		t.Fatalf("открытие копии: %v", err)
	}
	defer func() { _ = db.Close() }()
	var value string
	if err := db.QueryRow(`SELECT value_json FROM setting WHERE key='k'`).Scan(&value); err != nil {
		t.Fatalf("в копии нет закоммиченной записи: %v", err)
	}
	if value != `{"v":42}` {
		t.Fatalf("значение в копии = %q", value)
	}
	// Временных файлов после успешного бэкапа быть не должно.
	if tmp, _ := filepath.Glob(filepath.Join(filepath.Dir(copyPath), ".tmp-*")); len(tmp) != 0 {
		t.Fatalf("остались временные файлы: %v", tmp)
	}
}

// На обычном старте (схема уже актуальна) новых копий быть не должно: раньше
// бэкап делался при каждом запуске и вытеснял полезные копии.
func TestNoBackupWithoutMigration(t *testing.T) {
	testDriver(t)
	path := filepath.Join(t.TempDir(), "data", "library.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("первый Open: %v", err)
	}
	if _, err := first.DB.Exec(`INSERT INTO setting(key, value_json) VALUES('a','1')`); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	dir := filepath.Join(filepath.Dir(path), "backup")
	if got := backupFiles(t, dir); len(got) != 0 {
		t.Fatalf("при первом создании базы бэкап не нужен, найдено %v", got)
	}
	for i := 0; i < 3; i++ {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("повторный Open: %v", err)
		}
		_ = s.Close()
	}
	if got := backupFiles(t, dir); len(got) != 0 {
		t.Fatalf("на обычном старте появились копии: %v", got)
	}
}

// Когда существующая база требует миграции, копия делается один раз и данные в ней есть.
func TestBackupBeforeMigration(t *testing.T) {
	testDriver(t)
	path := filepath.Join(t.TempDir(), "data", "library.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.DB.Exec(`INSERT INTO setting(key, value_json) VALUES('before','yes')`); err != nil {
		t.Fatal(err)
	}
	// Имитируем «старую» базу: версия схемы ниже текущей.
	if _, err := s.DB.Exec(`DELETE FROM schema_version`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open после сброса версии: %v", err)
	}
	defer func() { _ = again.Close() }()
	names := backupFiles(t, filepath.Join(filepath.Dir(path), "backup"))
	if len(names) != 1 {
		t.Fatalf("перед миграцией копий: %d, ожидалась 1 (%v)", len(names), names)
	}
	var version int
	if err := again.DB.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("миграция не применилась: version=%d err=%v", version, err)
	}
}

// Держим не больше keep копий, но не удаляем свежие.
func TestBackupPrunesOldCopies(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		if err := s.backup(ctx, 5); err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
	}
	if got := backupFiles(t, filepath.Join(filepath.Dir(s.Path), "backup")); len(got) != 5 {
		t.Fatalf("копий после 7 бэкапов: %d, ожидалось 5", len(got))
	}
	// Каждая копия — валидная база.
	for _, name := range backupFiles(t, filepath.Join(filepath.Dir(s.Path), "backup")) {
		if st, err := os.Stat(filepath.Join(filepath.Dir(s.Path), "backup", name)); err != nil || st.Size() == 0 {
			t.Fatalf("копия %s пуста или недоступна: %v", name, err)
		}
	}
}
