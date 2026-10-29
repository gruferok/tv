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
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	// _pragma: busy_timeout — чтобы параллельные записи (API + фоновые задачи) не падали с SQLITE_BUSY;
	// WAL — быстрые чтения во время записи (нужно HLS-прокси и каталогу одновременно).
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(on)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: не удалось открыть базу: %w", err)
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: база не отвечает: %w", err)
	}
	if info, statErr := os.Stat(path); statErr == nil && info.Size() > 0 {
		if err := backup(context.Background(), db, path, 5); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("store: не удалось сделать бэкап перед миграцией: %w", err)
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		_ = db.Close()
		return nil, fmt.Errorf("store: не удалось проверить файл базы: %w", statErr)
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

// backup создаёт согласованный SQLite snapshot через VACUUM INTO: он включает
// подтверждённые WAL-транзакции, в отличие от копирования только основного файла.
func backup(ctx context.Context, db *sql.DB, path string, keep int) error {
	if keep < 1 {
		return errors.New("store: число хранимых бэкапов должно быть положительным")
	}
	dir := filepath.Join(filepath.Dir(path), "backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102-150405.000000000")
	base := filepath.Base(path) + "." + stamp
	tmpPath := filepath.Join(dir, base+".tmp")
	dstPath := filepath.Join(dir, base+".bak")
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", tmpPath); err != nil {
		return fmt.Errorf("SQLite snapshot: %w", err)
	}
	info, err := os.Stat(tmpPath)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return errors.New("SQLite snapshot пуст")
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	published = true

	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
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
	sortStrings(baks)
	for _, name := range baks[:len(baks)-keep] {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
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
