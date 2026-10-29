// Package log — структурированные логи orc: JSON-строки в файл (с суточной ротацией)
// плюс кольцевой буфер в памяти для API (GET /api/v1/debug/bundle).
//
// Правила (docs/06 §13):
//   - секреты не попадают в логи никогда: значения атрибутов с ключами token/pass/key/secret
//     заменяются на "***" до записи — и в файле, и в stderr, и в кольцевом буфере;
//     токен внутри URL («?token=…») и заголовка Bearer вычищается тоже;
//   - уровень и каталог берутся из orc.config.json (секция log);
//   - файл на день: logs/orc-2026-10-15.log, старше keepDays — удаляются.
package log

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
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
	a    slog.Handler
	b    slog.Handler
	ring *Logger
}

func (h *teeHandler) Enabled(ctx context.Context, lv slog.Level) bool { return h.a.Enabled(ctx, lv) }

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	attrs := map[string]any{}
	// Запись для файла и stderr собираем заново — с замаскированными атрибутами.
	// Раньше маскирование применялось только к кольцу, а в файл уходил исходный
	// slog.Record: токен лежал в logs/orc-*.log открытым текстом (ревью 1 H4,
	// 6 §6, 8 §3.3 — сверено в rev/2.md, X-3).
	safe := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		v := Redact(a.Key, a.Value.Any())
		attrs[a.Key] = v
		safe.AddAttrs(slog.Attr{Key: a.Key, Value: slog.AnyValue(v)})
		return true
	})
	// Кольцо небольшое (500 записей) — храним всё, что прошло уровень логирования:
	// его читает GET /api/v1/debug/bundle и экран «Диагностика» на ТВ.
	h.ring.push(Entry{Time: r.Time.UTC(), Level: r.Level.String(), Msg: r.Message, Attrs: attrs})
	if err := h.a.Handle(ctx, safe); err != nil {
		return err
	}
	if h.b != nil {
		return h.b.Handle(ctx, safe)
	}
	return nil
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	// Атрибуты, заданные через With(...), маскируются тоже: иначе «Log.With("token", …)»
	// ушёл бы в файл в открытом виде.
	red := make([]slog.Attr, 0, len(as))
	for _, a := range as {
		red = append(red, slog.Attr{Key: a.Key, Value: slog.AnyValue(Redact(a.Key, a.Value.Any()))})
	}
	return &teeHandler{a: h.a.WithAttrs(red), b: withAttrs(h.b, red), ring: h.ring}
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

// Redact маскирует значение, если ключ похож на секрет, и вычищает токен из URL.
func Redact(key string, v any) any {
	lk := strings.ToLower(key)
	for _, s := range sensitive {
		if strings.Contains(lk, strings.ToLower(s)) {
			return "***"
		}
	}
	if s, ok := v.(string); ok {
		if out, changed := scrubTokenInText(s); changed {
			return out
		}
	}
	return v
}

// tokenInQuery — параметр token в URL (query или единственный). Значение после
// него — секрет: AVPlay и <img> не умеют заголовки, поэтому токен ходит в URL.
var tokenInQuery = regexp.MustCompile(`(?i)([?&]token=)[^&\s"'<>]+`)

// bearerInText — заголовок Authorization: Bearer <токен>.
var bearerInText = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]+`)

// scrubTokenInText — маскирует токен внутри строки (URL с «?token=…», Bearer).
// Ключа у значения нет, а секрет в URL — такой же секрет, как в поле «token».
func scrubTokenInText(s string) (string, bool) {
	out := tokenInQuery.ReplaceAllString(s, "${1}***")
	out = bearerInText.ReplaceAllString(out, "${1}***")
	return out, out != s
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
