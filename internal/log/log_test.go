package log

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLevel(t *testing.T) {
	cases := []struct {
		in   string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"DEBUG", slog.LevelDebug},
		{" warn ", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"info", slog.LevelInfo},
		{"", slog.LevelInfo},
		{"чушь", slog.LevelInfo},
	}
	for _, c := range cases {
		if got := parseLevel(c.in); got != c.want {
			t.Errorf("parseLevel(%q) = %v, ожидалось %v", c.in, got, c.want)
		}
	}
}

// Кольцевой буфер — то, что морда показывает в «Состоянии». Молча потерять
// запись здесь значит лишить заказчика единственного источника диагностики.
func TestRecentRing(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir, Component: "test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	for _, msg := range []string{"первая", "вторая", "третья"} {
		l.Info(msg)
	}
	recent := l.Recent(10)
	if len(recent) != 3 {
		t.Fatalf("Recent(10) вернул %d записей, ожидалось 3", len(recent))
	}
	// Свежие — в конце: морда показывает список как есть.
	if recent[len(recent)-1].Msg != "третья" {
		t.Fatalf("последняя запись = %q, ожидалась «третья»", recent[len(recent)-1].Msg)
	}
	if recent[0].Msg != "первая" {
		t.Fatalf("первая запись = %q, ожидалась «первая»", recent[0].Msg)
	}
	if recent[0].Level != "INFO" {
		t.Errorf("уровень = %q, ожидался INFO", recent[0].Level)
	}

	// Recent(0) — все записи, а не пусто.
	if len(l.Recent(0)) != 3 {
		t.Errorf("Recent(0) = %d записей, ожидалось 3", len(l.Recent(0)))
	}
}

func TestNewCreatesDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs", "nested")
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()
	l.Info("запись")
	path := l.FilePath()
	if !strings.HasPrefix(filepath.Base(path), "orc-") || filepath.Ext(path) != ".log" {
		t.Fatalf("FilePath() = %q, ожидался orc-<дата>.log", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("файл лога не создан: %v", err)
	}
	if !strings.Contains(string(data), "запись") {
		t.Fatalf("в файле лога нет записи: %s", data)
	}
}

func TestNewDefaultsKeepDays(t *testing.T) {
	// KeepDays <= 0 не должен приводить к падению или к немедленной очистке.
	l, err := New(Options{Level: "info", Dir: t.TempDir(), KeepDays: 0})
	if err != nil {
		t.Fatalf("New с KeepDays=0: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestRedactText — секрет в query уезжает в логи из сообщений (адреса плейлистов,
// ответы TorrServer), поэтому маскируется и в тексте, а не только в атрибутах.
func TestRedactText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"http://10.0.0.2:8001/api/v1/hls/s_1/seg0.ts?token=SECRET1", "http://10.0.0.2:8001/api/v1/hls/s_1/seg0.ts?token=***"},
		{"?token=SECRET2&x=1", "?token=***&x=1"},
		{"GET /a.m3u8?Token=SECRET3", "GET /a.m3u8?Token=***"},
		{"?password=SECRET4;key=SECRET5", "?password=***;key=***"},
		{"http://host/api?monkey=1", "http://host/api?monkey=1"}, // не секрет
		{"обычное сообщение", "обычное сообщение"},
		{"", ""},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}

// TestSecretsNeverReachFile — блокер-класс «секрет в файле лога»: проверяем оба
// приёмника (файл и кольцо), а не только кольцо, как раньше.
func TestSecretsNeverReachFile(t *testing.T) {
	l, err := New(Options{Level: "info", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("открываю плейлист http://host/x.m3u8?token=test-secret-1")
	l.Warn("ответ TorrServer", "url", "http://127.0.0.1:8090/gst/abc/master.m3u8?token=test-secret-2")
	l.Error("запрос", "token", "test-secret-3", "password", "test-secret-4")
	l.Info("группа", slog.Group("auth", slog.String("token", "test-secret-5")))

	raw, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatalf("файл лога: %v", err)
	}
	file := string(raw)
	for _, secret := range []string{"test-secret-1", "test-secret-2", "test-secret-3", "test-secret-4", "test-secret-5"} {
		if strings.Contains(file, secret) {
			t.Errorf("секрет %q попал в файл лога:\n%s", secret, file)
		}
	}
	for _, e := range l.Recent(0) {
		blob := e.Msg
		for _, v := range e.Attrs {
			blob += fmt.Sprint(v)
		}
		if strings.Contains(blob, "test-secret") {
			t.Errorf("секрет попал в кольцо: %q", blob)
		}
	}
	// Маскировка не должна съесть сам лог: записи на месте.
	if !strings.Contains(file, "открываю плейлист") {
		t.Errorf("в файле нет сообщения:\n%s", file)
	}
}

// TestRotateOnDayChange — ротация «по суткам» раньше жила только до перезапуска:
// rotate вызывался из New, поэтому ночью orc продолжал писать во вчерашний файл.
func TestRotateOnDayChange(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("первый день")
	first := l.FilePath()

	// Переводим «часы» писателя на завтра: Write обязан сам открыть новый файл.
	tomorrow := time.Now().AddDate(0, 0, 1)
	l.w.mu.Lock()
	l.w.now = func() time.Time { return tomorrow }
	l.w.mu.Unlock()

	l.Info("второй день")
	second := l.FilePath()
	if first == second {
		t.Fatalf("файл не сменился после смены суток: %q", first)
	}
	if filepath.Base(second) != "orc-"+tomorrow.Format("2006-01-02")+".log" {
		t.Fatalf("FilePath() = %q, ожидался файл на завтра", second)
	}
	for path, want := range map[string]string{first: "первый день", second: "второй день"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("чтение %s: %v", path, err)
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("в %s нет %q: %s", filepath.Base(path), want, data)
		}
	}
}
