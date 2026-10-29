// Package log — структурированные логи orc: JSON-строки в файл (с суточной ротацией)
// плюс кольцевой буфер в памяти для API (GET /api/v1/debug/bundle).
//
// Правила (docs/06 §13):
//   - секреты не попадают в логи никогда: значения атрибутов с ключами token/pass/key/secret
//     заменяются на "***" до записи;
//   - уровень и каталог берутся из orc.config.json (секция log);
//   - файл на день: logs/orc-2026-10-15.log, старше keepDays — удаляются.
package log

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const ringSize = 500

// Entry — одна запись лога в кольцевом буфере.
type Entry struct {
	Time  time.Time      `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Options — параметры логгера (из секции log конфига).
type Options struct {
	Level     string // debug|info|warn|error
	Dir       string // каталог логов
	KeepDays  int    // сколько дней хранить файлы
	ToStderr  bool   // дублировать в stderr (режим --debug)
	Component string // имя компонента, добавляется во все записи
}

// Logger — логгер с файлом и кольцевым буфером.
type Logger struct {
	*slog.Logger

	mu   sync.Mutex
	ring []Entry

	// fmu защищает файл и его дату. Запись идёт через dayWriter, поэтому
	// суточная ротация происходит на любой записи, а не только при старте
	// (ревью 8, S5; подтверждено агентами 1, 2, 9).
	fmu  sync.Mutex
	file *os.File
	dir  string
	day  string
	keep int
	opts Options
}

// New создаёт логгер. Каталог создаётся при необходимости.
func New(opts Options) (*Logger, error) {
	if opts.KeepDays <= 0 {
		opts.KeepDays = 14
	}
	if opts.Dir == "" {
		opts.Dir = "logs"
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, err
	}
	l := &Logger{ring: make([]Entry, 0, ringSize), dir: opts.Dir, keep: opts.KeepDays, opts: opts}
	if err := l.rotate(time.Now()); err != nil {
		return nil, err
	}
	l.cleanupOld()
	l.Logger = slog.New(l.handler())
	return l, nil
}

// dayWriter — io.Writer, который перед каждой записью проверяет смену суток.
type dayWriter struct{ l *Logger }

func (w dayWriter) Write(p []byte) (int, error) {
	w.l.fmu.Lock()
	defer w.l.fmu.Unlock()
	if err := w.l.rotate(time.Now()); err != nil {
		return 0, err
	}
	return w.l.file.Write(p)
}

// rotate открывает файл на текущую дату. Вызывать под fmu. При смене суток
// закрывает вчерашний файл и удаляет файлы старше keepDays.
func (l *Logger) rotate(now time.Time) error {
	day := now.Format("2006-01-02")
	if l.file != nil && l.day == day {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(l.dir, "orc-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	changed := l.file != nil
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file, l.day = f, day
	if changed {
		l.cleanupOld()
	}
	return nil
}

// handler — slog.Handler: JSON в файл (через dayWriter) + кольцо + опционально stderr.
func (l *Logger) handler() slog.Handler {
	level := parseLevel(l.opts.Level)
	base := slog.NewJSONHandler(dayWriter{l: l}, &slog.HandlerOptions{Level: level})
	if l.opts.ToStderr {
		return &teeHandler{a: base, b: slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}), ring: l}
	}
	return &teeHandler{a: base, ring: l}
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Recent возвращает последние n записей (свежие — в конце).
func (l *Logger) Recent(n int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.ring) {
		n = len(l.ring)
	}
	out := make([]Entry, n)
	copy(out, l.ring[len(l.ring)-n:])
	return out
}

// FilePath — путь текущего файла лога (для диагностики).
func (l *Logger) FilePath() string {
	l.fmu.Lock()
	defer l.fmu.Unlock()
	return filepath.Join(l.dir, "orc-"+l.day+".log")
}

// Close закрывает файл лога.
func (l *Logger) Close() error {
	l.fmu.Lock()
	defer l.fmu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// push добавляет запись в кольцо (вызывается из handler'а под mu).
func (l *Logger) push(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ring) == ringSize {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = e
		return
	}
	l.ring = append(l.ring, e)
}

func (l *Logger) cleanupOld() {
	cut := time.Now().AddDate(0, 0, -l.keep)
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "orc-") || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(e.Name(), "orc-"), ".log")
		t, err := time.Parse("2006-01-02", day)
		if err == nil && t.Before(cut) {
			_ = os.Remove(filepath.Join(l.dir, e.Name()))
		}
	}
}

// teeHandler — пишет в основной handler и в кольцо (для API), плюс дублирует при ToStderr.
type teeHandler struct {
	a    slog.Handler
	b    slog.Handler
	ring *Logger
}

func (h *teeHandler) Enabled(ctx context.Context, lv slog.Level) bool { return h.a.Enabled(ctx, lv) }

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	// Маскируем ДО записи в любой приёмник: и файл, и stderr, и кольцо получают
	// уже очищенную запись (ревью 8, S4).
	rr := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		rr.AddAttrs(redactAttr(a))
		return true
	})
	attrs := map[string]any{}
	rr.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	// Кольцо небольшое (500 записей) — храним всё, что прошло уровень логирования:
	// его читает GET /api/v1/debug/bundle и экран «Диагностика» на ТВ.
	h.ring.push(Entry{Time: rr.Time.UTC(), Level: rr.Level.String(), Msg: rr.Message, Attrs: attrs})
	if err := h.a.Handle(ctx, rr); err != nil {
		return err
	}
	if h.b != nil {
		return h.b.Handle(ctx, rr)
	}
	return nil
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	masked := make([]slog.Attr, len(as))
	for i, a := range as {
		masked[i] = redactAttr(a)
	}
	return &teeHandler{a: h.a.WithAttrs(masked), b: withAttrs(h.b, masked), ring: h.ring}
}

// redactAttr маскирует атрибут с секретным ключом, рекурсивно обходя группы.
func redactAttr(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		inner := a.Value.Group()
		out := make([]any, 0, len(inner))
		for _, ga := range inner {
			out = append(out, redactAttr(ga))
		}
		return slog.Group(a.Key, out...)
	}
	if isSensitive(a.Key) {
		return slog.String(a.Key, "***")
	}
	return a
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	return &teeHandler{a: h.a.WithGroup(name), b: withGroup(h.b, name), ring: h.ring}
}

func withAttrs(h slog.Handler, as []slog.Attr) slog.Handler {
	if h == nil {
		return nil
	}
	return h.WithAttrs(as)
}

func withGroup(h slog.Handler, name string) slog.Handler {
	if h == nil {
		return nil
	}
	return h.WithGroup(name)
}

// sensitive — ключи, значения которых нельзя писать в лог целиком (docs/06 §13).
var sensitive = []string{"token", "pass", "password", "apiKey", "apikey", "key", "secret", "authorization"}

// Redact маскирует значение, если ключ похож на секрет.
func Redact(key string, v any) any {
	if isSensitive(key) {
		return "***"
	}
	return v
}

func isSensitive(key string) bool {
	lk := strings.ToLower(key)
	for _, s := range sensitive {
		if strings.Contains(lk, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// RedactJSON проходит по JSON-объекту и маскирует секретные поля (для debug/bundle).
func RedactJSON(raw []byte) json.RawMessage {
	var obj any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return json.RawMessage(`{}`)
	}
	obj = redactValue(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t[k] = Redact(k, redactValue(t[k]))
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	default:
		return v
	}
}
