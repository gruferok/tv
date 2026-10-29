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
	return l, nil
}

// rotate открывает файл на текущую дату (при смене суток — закрывает вчерашний).
func (l *Logger) rotate(now time.Time) error {
	day := now.Format("2006-01-02")
	if l.file != nil && l.day == day {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(l.dir, "orc-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file, l.day = f, day
	l.Logger = slog.New(l.handler(f))
	return nil
}

// handler — slog.Handler: JSON в файл + кольцо + опционально stderr.
func (l *Logger) handler(f *os.File) slog.Handler {
	level := parseLevel(l.opts.Level)
	base := slog.NewJSONHandler(f, &slog.HandlerOptions{Level: level})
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
	l.mu.Lock()
	defer l.mu.Unlock()
	return filepath.Join(l.dir, "orc-"+l.day+".log")
}

// Close закрывает файл лога.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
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
	a     slog.Handler
	b     slog.Handler
	ring  *Logger
	group string
}

func (h *teeHandler) Enabled(ctx context.Context, lv slog.Level) bool { return h.a.Enabled(ctx, lv) }

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		a = redactSlogAttrAt(a, h.group)
		clean.AddAttrs(a)
		flattenAttr(attrs, a.Key, a.Value)
		return true
	})
	// Секрет удаляется до любого sink: файл, stderr и кольцо получают одну
	// и ту же очищенную запись.
	h.ring.push(Entry{Time: clean.Time.UTC(), Level: clean.Level.String(), Msg: clean.Message, Attrs: attrs})
	if err := h.a.Handle(ctx, clean); err != nil {
		return err
	}
	if h.b != nil {
		return h.b.Handle(ctx, clean)
	}
	return nil
}

func redactSlogAttr(a slog.Attr) slog.Attr { return redactSlogAttrAt(a, "") }

func redactSlogAttrAt(a slog.Attr, group string) slog.Attr {
	a.Value = a.Value.Resolve()
	fullKey := a.Key
	if group != "" {
		fullKey = group + "." + fullKey
	}
	if Redact(fullKey, "") == "***" {
		a.Value = slog.StringValue("***")
		return a
	}
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		for i := range group {
			group[i] = redactSlogAttrAt(group[i], fullKey)
		}
		a.Value = slog.GroupValue(group...)
	}
	return a
}

func flattenAttr(dst map[string]any, key string, value slog.Value) {
	value = value.Resolve()
	if value.Kind() == slog.KindGroup {
		for _, child := range value.Group() {
			name := child.Key
			if key != "" {
				name = key + "." + name
			}
			flattenAttr(dst, name, child.Value)
		}
		return
	}
	dst[key] = value.Any()
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(as))
	for i, a := range as {
		clean[i] = redactSlogAttrAt(a, h.group)
	}
	return &teeHandler{a: h.a.WithAttrs(clean), b: withAttrs(h.b, clean), ring: h.ring, group: h.group}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	group := name
	if h.group != "" {
		group = h.group + "." + name
	}
	return &teeHandler{a: h.a.WithGroup(name), b: withGroup(h.b, name), ring: h.ring, group: group}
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
	lk := strings.ToLower(key)
	for _, s := range sensitive {
		if strings.Contains(lk, strings.ToLower(s)) {
			return "***"
		}
	}
	return v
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
