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
	w    *dayWriter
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
	w := &dayWriter{dir: opts.Dir, keep: opts.KeepDays}
	if err := w.rotate(time.Now()); err != nil {
		return nil, err
	}
	l := &Logger{ring: make([]Entry, 0, ringSize), w: w, opts: opts}
	l.Logger = slog.New(l.handler())
	w.cleanupOld()
	return l, nil
}

// dayWriter — файл журнала на текущие сутки. Дату проверяет сам Write, поэтому
// orc, проработавший ночь, продолжает писать в новый файл: раньше rotate
// вызывался только из New, и «суточная ротация» существовала лишь до перезапуска
// (находка 4 агентов).
type dayWriter struct {
	mu   sync.Mutex
	dir  string
	keep int
	day  string
	f    *os.File
	now  func() time.Time // подменяется в тестах, чтобы проверить смену суток
}

func (w *dayWriter) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// rotate открывает файл на дату now (при смене суток закрывает вчерашний).
func (w *dayWriter) rotate(now time.Time) error {
	day := now.Format("2006-01-02")
	if w.f != nil && w.day == day {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(w.dir, "orc-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	old := w.f
	w.f, w.day = f, day
	if old != nil {
		_ = old.Close()
		w.cleanupOld()
	}
	return nil
}

// Write пишет в файл текущих суток, при необходимости переоткрывая его.
func (w *dayWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock()
	if w.f == nil {
		if err := w.rotate(now); err != nil {
			return 0, err
		}
	} else if w.day != now.Format("2006-01-02") {
		// Ошибку переоткрытия не отдаём наружу: потерять запись хуже, чем
		// дописать её вчерашний файл и попробовать снова на следующей строке.
		_ = w.rotate(now)
	}
	return w.f.Write(p)
}

func (w *dayWriter) Path() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return ""
	}
	return filepath.Join(w.dir, "orc-"+w.day+".log")
}

func (w *dayWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// handler — slog.Handler: JSON в файл + кольцо + опционально stderr.
func (l *Logger) handler() slog.Handler {
	level := parseLevel(l.opts.Level)
	base := slog.NewJSONHandler(l.w, &slog.HandlerOptions{Level: level})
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
func (l *Logger) FilePath() string { return l.w.Path() }

// Close закрывает файл лога.
func (l *Logger) Close() error { return l.w.Close() }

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

// cleanupOld удаляет файлы старше keep суток (вызывается при ротации).
func (w *dayWriter) cleanupOld() {
	cut := time.Now().AddDate(0, 0, -w.keep)
	entries, err := os.ReadDir(w.dir)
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
			_ = os.Remove(filepath.Join(w.dir, e.Name()))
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
	/* Чистим запись ОДИН раз и до всех приёмников. Раньше Redact применялся
	   только к атрибутам, которые складывались в кольцо, а в файл и в stderr
	   уходил исходный record: «?token=<секрет>» из сообщения и значение поля
	   token= оставались в logs/orc-*.log (воспроизведено: test-secret в файле,
	   в кольце — «***»). Теперь оба sink и кольцо получают одну очищенную копию. */
	clean := sanitizeRecord(r)
	attrs := map[string]any{}
	clean.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	// Кольцо небольшое (500 записей) — храним всё, что прошло уровень логирования:
	// его читает GET /api/v1/debug/bundle и экран «Диагностика» на ТВ.
	h.ring.push(Entry{Time: clean.Time.UTC(), Level: clean.Level.String(), Msg: clean.Message, Attrs: attrs})
	if err := h.a.Handle(ctx, clean); err != nil {
		return err
	}
	if h.b != nil {
		return h.b.Handle(ctx, clean)
	}
	return nil
}

// sanitizeRecord копирует запись, маскируя секреты в сообщении и в атрибутах.
func sanitizeRecord(r slog.Record) slog.Record {
	out := slog.NewRecord(r.Time, r.Level, RedactText(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(sanitizeAttr(a))
		return true
	})
	return out
}

// sanitizeAttr маскирует значение по имени ключа (token/pass/…) и, если значение
// строка, ещё и секреты внутри URL/текста.
func sanitizeAttr(a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		clean := make([]slog.Attr, 0, len(group))
		for _, g := range group {
			clean = append(clean, sanitizeAttr(g))
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}
	}
	v := Redact(a.Key, a.Value.Any())
	if text, ok := v.(string); ok {
		v = RedactText(text)
	}
	return slog.Attr{Key: a.Key, Value: slog.AnyValue(v)}
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &teeHandler{a: h.a.WithAttrs(as), b: withAttrs(h.b, as), ring: h.ring}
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

// reSecretQuery — секрет в query-параметре или в тексте URL: «?token=abc»,
// «&password=…», «;key=…». Такие строки попадают в сообщения (адреса плейлистов,
// ответы TorrServer), поэтому маскируются и в тексте, а не только в атрибутах.
var reSecretQuery = regexp.MustCompile(`(?i)([?&;](?:token|key|secret|pass|password|authorization)=)[^&\s"'#;]+`)

// RedactText маскирует секреты внутри произвольного текста (URL, ответы HTTP).
func RedactText(s string) string {
	if s == "" || !strings.ContainsAny(s, "?&;") {
		return s
	}
	return reSecretQuery.ReplaceAllString(s, "${1}***")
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
