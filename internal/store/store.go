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
	"sort"
	"sync/atomic"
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
//
// Бэкап делается ТОЛЬКО когда существующая база требует миграции, и через
// `VACUUM INTO` на открытом соединении: раньше файл копировался побайтово на
// каждом старте, а при журнале WAL закоммиченные данные лежат в `-wal`, поэтому
// копия `.db` не содержала свежих записей (ревью 2026-10-29, C08).
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("store: не задан путь к базе")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("store: каталог базы недоступен: %w", err)
	}
	existed := false
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		existed = true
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
	ctx := context.Background()
	cur, err := s.schemaVersion(ctx)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: не удалось прочитать версию схемы: %w", err)
	}
	if existed && cur < SchemaVersion {
		if err := s.backup(ctx, 5); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("store: не удалось сделать бэкап перед миграцией: %w", err)
		}
	}
	if _, err := s.Migrate(ctx); err != nil {
		_ = db.Close()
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

// schemaVersion возвращает применённую версию схемы (0, если таблицы ещё нет).
func (s *Store) schemaVersion(ctx context.Context) (int, error) {
	var tables int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_version'`).Scan(&tables); err != nil {
		return 0, err
	}
	if tables == 0 {
		return 0, nil
	}
	var cur int
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&cur); err != nil {
		return 0, err
	}
	return cur, nil
}

// backup делает целостную копию базы через `VACUUM INTO` и оставляет не более
// keep копий.
//
// `VACUUM INTO` читает базу через SQLite (включая журнал WAL) и не требует
// остановки записи. Копия сначала пишется во временный файл, затем атомарно
// переименовывается: недописанный бэкап не должен попадать в набор.
func (s *Store) backup(ctx context.Context, keep int) error {
	dir := filepath.Join(filepath.Dir(s.Path), "backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*.bak")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	// VACUUM INTO требует, чтобы целевого файла не было.
	_ = os.Remove(tmpPath)
	if _, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("VACUUM INTO: %w", err)
	}
	if st, err := os.Stat(tmpPath); err != nil || st.Size() == 0 {
		_ = os.Remove(tmpPath)
		if err != nil {
			return err
		}
		return fmt.Errorf("бэкап пуст")
	}
	stamp := time.Now().Format("20060102-150405.000000000")
	final := filepath.Join(dir, fmt.Sprintf("%s.%s.bak", filepath.Base(s.Path), stamp))
	if err := os.Rename(tmpPath, final); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	pruneBackups(dir, keep)
	return nil
}

// pruneBackups оставляет keep последних копий (имена содержат метку времени,
// поэтому сортировка по имени = сортировка по времени).
func pruneBackups(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var baks []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".bak" {
			baks = append(baks, e.Name())
		}
	}
	if len(baks) <= keep {
		return
	}
	sort.Strings(baks)
	for _, name := range baks[:len(baks)-keep] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// NewID генерирует идентификатор вида prefix_<hex> (m_5f3a…, f_9c01…, s_7f3a…).
//
// 16 случайных байт (128 бит), а не 4: с 32-битным хвостом после ~77 тысяч
// объектов вероятность коллизии приближается к 50 %, а ID — это первичный
// ключ (m_/f_/p_) и имя каталога кэша (s_), то есть коллизия означает
// «два фильма — одна запись» или «две сессии — один каталог» (ревью 2026-10-29, C17).
func NewID(prefix string) string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand не работает только в вырожденном окружении; fallback
		// всё равно должен быть уникальным, поэтому берём нано + счётчик.
		return fmt.Sprintf("%s_%d%04x", prefix, time.Now().UnixNano(), atomic.AddUint64(&idSeq, 1)&0xffff)
	}
	return prefix + "_" + hex.EncodeToString(buf)
}

var idSeq uint64

// nowISO — единый формат времени в БД: UTC, RFC3339.
func nowISO() string { return time.Now().UTC().Format(time.RFC3339) }
