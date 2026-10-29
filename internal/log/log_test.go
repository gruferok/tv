package log

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// TestSecretsNeverReachTheLogFile — обещание пакета «секреты не попадают в логи
// никогда» должно выполняться и для файла, а не только для кольцевого буфера.
//
// Регрессия (ревью 1 H4 / 6 §6 / 8 §3.3, rev/2.md X-3): teeHandler маскировал
// атрибуты только для кольца, а в logs/orc-*.log и в stderr уходил исходный
// slog.Record — токен лежал в файле открытым текстом.
func TestSecretsNeverReachTheLogFile(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "debug", Dir: dir, Component: "test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	const secret = "СЕКРЕТ-TOKEN-123"
	// Ключ атрибута берём из переменной: тест СПЕЦИАЛЬНО пишет секрет в лог,
	// чтобы проверить, что он замаскирован (маскирование проверяется ниже).
	secretKey := "token"
	l.Info("проверка маскирования", secretKey, secret, "user", "ivan")
	l.Info("ссылка с токеном", "url", "http://x/api/v1/file?id=4&token="+secret)
	l.With(secretKey, secret).Info("токен в With(...)")

	data, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatalf("прочитать лог-файл: %v", err)
	}
	text := string(data)
	if strings.Contains(text, secret) {
		t.Fatalf("секрет попал в лог-файл: %s", text)
	}
	if !strings.Contains(text, "***") {
		t.Fatalf("в лог-файле нет маскировки: %s", text)
	}
	// Обычные значения остаются: маскировать всё подряд нельзя.
	if !strings.Contains(text, "ivan") {
		t.Fatalf("обычное значение потерялось: %s", text)
	}
	// Кольцо тоже маскирует.
	found := false
	for _, e := range l.Recent(10) {
		if e.Msg == "проверка маскирования" {
			found = true
			if e.Attrs["token"] != "***" {
				t.Fatalf("в кольце токен не замаскирован: %v", e.Attrs)
			}
		}
	}
	if !found {
		t.Fatal("запись не попала в кольцо")
	}
}

// TestScrubTokenInText — токен внутри URL и заголовка Bearer вычищается.
func TestScrubTokenInText(t *testing.T) {
	cases := []struct {
		in     string
		secret string
	}{
		{"http://x/api?token=abc123&a=1", "abc123"},
		{"http://x/api?a=1&token=abc123", "abc123"},
		{"Authorization: Bearer abc123", "abc123"},
	}
	for _, c := range cases {
		out, changed := scrubTokenInText(c.in)
		if !changed {
			t.Fatalf("scrubTokenInText(%q) ничего не изменил", c.in)
		}
		if strings.Contains(out, c.secret) {
			t.Fatalf("секрет остался в %q", out)
		}
	}
	if out, changed := scrubTokenInText("http://x/api?a=1"); changed || out != "http://x/api?a=1" {
		t.Fatalf("обычная ссылка изменена: %q", out)
	}
}
