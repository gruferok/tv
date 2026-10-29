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

// TestRedactSecretsInAllOutputs — маскирование действует для ВСЕХ носителей:
// файл, кольцо (и stderr — тот же record). Раньше Redact применялся только к
// кольцу, а файл и stderr получали исходный record (ревью 25.10: аг.1 H4,
// аг.8 §3.3); «token=…» в URL маскируется по содержимому (аг.6 №6).
func TestRedactSecretsInAllOutputs(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("доступ",
		"token", "super-secret-token",
		"url", "http://pc:8001/api/v1/hls/abc/master.m3u8?token=abcd1234&x=1",
		"err", "upstream вернул http://x/gst/y?token=deadbeef")

	data, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatalf("чтение файла лога: %v", err)
	}
	text := string(data)
	for _, secret := range []string{"super-secret-token", "abcd1234", "deadbeef"} {
		if strings.Contains(text, secret) {
			t.Fatalf("секрет %q попал в файл лога: %s", secret, text)
		}
	}
	if !strings.Contains(text, "***") {
		t.Fatalf("в файле нет маски ***: %s", text)
	}

	recent := l.Recent(1)
	if len(recent) != 1 {
		t.Fatalf("Recent(1) вернул %d записей", len(recent))
	}
	attrs := recent[0].Attrs
	if attrs["token"] != "***" {
		t.Errorf("кольцо: token = %v, ожидалась маска", attrs["token"])
	}
	url, _ := attrs["url"].(string)
	if strings.Contains(url, "abcd1234") || !strings.Contains(url, "token=***") {
		t.Errorf("кольцо: URL не отмаскирован: %q", url)
	}
	errMsg, _ := attrs["err"].(string)
	if strings.Contains(errMsg, "deadbeef") || !strings.Contains(errMsg, "token=***") {
		t.Errorf("кольцо: ошибка не отмаскирована: %q", errMsg)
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
