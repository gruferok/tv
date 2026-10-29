// Package store — доступ к SQLite: подключение, миграции, репозитории (docs/06 §4).
//
// Правило архитектуры: никакой другой пакет не обращается к таблицам напрямую —
// только через методы этого пакета.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // чистый Go-драйвер, без CGO (одиночный orc.exe на Windows)
)

//go:embed schema.sql
var schemaSQL string

// SchemaVersion — текущая версия схемы. Миграции — только вперёд (docs/06 §4).
const SchemaVersion = 1

// Store — подключение к БД и репозитории.
type Store struct {
	DB       *sql.DB
	Path     string
	Media    *MediaRepo
	Torrents *TorrentRepo
	Playback *PlaybackRepo
	Subs     *SubtitleRepo
	Net      *NetRepo
	Jobs     *JobRepo
	Settings *SettingRepo
}

// Open открывает базу (создаёт каталог и файл при необходимости) и применяет миграции.
// Перед первой миграцией делается автобэкап файла (data/backup/, храним 5 копий).
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("store: не задан путь к базе")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("store: каталог базы недоступен: %w", err)
	}
	if _, err := os.Stat(path); err == nil {
		if err := backup(path, 5); err != nil {
			return nil, fmt.Errorf("store: не удалось сделать бэкап перед миграцией: %w", err)
		}
	}
	// _pragma: busy_timeout — чтобы параллельные записи (API + фоновые задачи) не падали с SQLITE_BUSY;
	// WAL — быстрые чтения во время записи (нужно HLS-прокси и каталогу одновременно).
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(on)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: не удалось открыть базу: %w", err)
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("store: база не отвечает: %w", err)
	}
	s := &Store{DB: db, Path: path}
	if _, err := s.Migrate(context.Background()); err != nil {
		return nil, err
	}
	s.Media = &MediaRepo{s: s}
	s.Torrents = &TorrentRepo{s: s}
	s.Playback = &PlaybackRepo{s: s}
	s.Subs = &SubtitleRepo{s: s}
	s.Net = &NetRepo{s: s}
	s.Jobs = &JobRepo{s: s}
	s.Settings = &SettingRepo{s: s}
	return s, nil
}

// Close закрывает базу.
func (s *Store) Close() error { return s.DB.Close() }

// Migrate применяет схему и возвращает итоговую версию.
func (s *Store) Migrate(ctx context.Context) (int, error) {
	if _, err := s.DB.ExecContext(ctx, schemaSQL); err != nil {
		return 0, fmt.Errorf("store: миграция не применилась: %w", err)
	}
	var cur int
	row := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`)
	if err := row.Scan(&cur); err != nil {
		return 0, err
	}
	if cur < SchemaVersion {
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO schema_version(version, applied_at) VALUES(?, ?)`,
			SchemaVersion, nowISO()); err != nil {
			return 0, err
		}
		cur = SchemaVersion
	}
	return cur, nil
}

// Setting возвращает сохранённое значение (или "", false).
func (s *Store) Setting(ctx context.Context, key string) (string, bool, error) {
	return s.Settings.Get(ctx, key)
}

// backup копирует файл базы в <dir>/backup/ и оставляет не более keep копий.
func backup(path string, keep int) error {
	dir := filepath.Join(filepath.Dir(path), "backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stamp := time.Now().Format("20060102-150405.000000000")
	dstPath := filepath.Join(dir, fmt.Sprintf("%s.%s.bak", filepath.Base(path), stamp))

	// Копирование только .db некорректно при WAL: подтверждённые записи могут
	// оставаться в -wal. VACUUM INTO создаёт согласованный SQLite snapshot,
	// включая committed WAL frames, при этом не копирует файлы БД по отдельности.
	dsn := "file:" + filepath.ToSlash(path) + "?mode=rw&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("не открыть базу для snapshot: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return fmt.Errorf("база не отвечает при создании snapshot: %w", err)
	}
	into := "VACUUM INTO '" + strings.ReplaceAll(dstPath, "'", "''") + "'"
	if _, err := db.ExecContext(ctx, into); err != nil {
		_ = db.Close()
		return fmt.Errorf("VACUUM INTO snapshot: %w", err)
	}
	if err := db.Close(); err != nil {
		_ = os.Remove(dstPath)
		return fmt.Errorf("закрыть соединение snapshot: %w", err)
	}
	if err := verifyBackup(dstPath); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	// Режем старые копии: держим keep последних.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var baks []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".bak" {
			baks = append(baks, e.Name())
		}
	}
	if len(baks) <= keep {
		return nil
	}
	// Имена содержат метку времени, поэтому сортировка по имени = сортировка по времени.
	sortStrings(baks)
	for _, name := range baks[:len(baks)-keep] {
		_ = os.Remove(filepath.Join(dir, name))
	}
	return nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func verifyBackup(path string) error {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		return fmt.Errorf("открыть созданный backup: %w", err)
	}
	defer db.Close()
	var result string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("проверить целостность backup: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("backup повреждён: integrity_check вернул %q", result)
	}
	return nil
}

// NewID генерирует идентификатор вида prefix_xxxxxxxx (m_101, f_55, s_7f3a, j_12).
func NewID(prefix string) string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(buf)
}

// nowISO — единый формат времени в БД: UTC, RFC3339.
func nowISO() string { return time.Now().UTC().Format(time.RFC3339) }
