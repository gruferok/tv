package log

import (
	"encoding/json"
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

// RecentLevel должен фильтровать по уровню ДО отсечения по количеству:
// иначе плотный лог с ?tail=5&level=error даёт пустой ответ, хотя ошибки
// в кольце есть — фильтр «съедал» хвост (h_admin.go handleLogs).
func TestRecentLevelFiltersBeforeTruncation(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "debug", Dir: dir, Component: "test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	// 500 записей: ошибка через каждую 10-ю (i=0,10,...,490 → 50 ошибок),
	// последние 5 (i=495..499) — INFO, не error.
	for i := 0; i < 500; i++ {
		msg := fmt.Sprintf("msg-%03d", i)
		if i%10 == 0 {
			l.Error(msg)
		} else {
			l.Info(msg)
		}
	}

	// Старое поведение: Recent(5) = последние 5 (все INFO) → фильтр error → пусто.
	oldWay := l.Recent(5)
	oldFiltered := 0
	for _, e := range oldWay {
		if strings.EqualFold(e.Level, "error") {
			oldFiltered++
		}
	}
	if oldFiltered != 0 {
		t.Fatalf("старое поведение должно давать пустоту, получил %d error в хвосте 5", oldFiltered)
	}

	// Новое поведение: RecentLevel(5, "error") — 5 последних ошибок.
	got := l.RecentLevel(5, "error")
	if len(got) != 5 {
		t.Fatalf("RecentLevel(5, error) = %d записей, ожидалось 5", len(got))
	}
	for _, e := range got {
		if e.Level != "ERROR" {
			t.Errorf("уровень = %q, ожидался ERROR", e.Level)
		}
	}
	// Самые новые ошибки — в конце: msg-450 … msg-490 в порядке возрастания времени.
	if got[0].Msg != "msg-450" {
		t.Errorf("первая ошибка = %q, ожидалась msg-450", got[0].Msg)
	}
	if got[len(got)-1].Msg != "msg-490" {
		t.Errorf("последняя ошибка = %q, ожидалась msg-490", got[len(got)-1].Msg)
	}

	// RecentLevel(0, error) — все 50 ошибок, не пусто.
	if got := l.RecentLevel(0, "error"); len(got) != 50 {
		t.Errorf("RecentLevel(0, error) = %d записей, ожидалось 50", len(got))
	}

	// RecentLevel(5, "info") — последние 5 INFO (не путать с errors).
	info := l.RecentLevel(5, "info")
	if len(info) != 5 {
		t.Fatalf("RecentLevel(5, info) = %d записей, ожидалось 5", len(info))
	}
	if info[len(info)-1].Msg != "msg-499" {
		t.Errorf("последняя info = %q, ожидалась msg-499", info[len(info)-1].Msg)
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

// Секреты не должны попадать НИ В ОДИН sink: раньше редактировалась только
// запись для кольцевого буфера, а файл и stderr получали исходную (ревью 2026-10-29, C05).
func TestSecretsRedactedInFileAndRing(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("проба",
		"token", "attr-secret",
		"url", "http://192.168.1.5:8000/api/v1/hls/s_7f3a/master.m3u8?token=url-secret",
		"err", "запрос не удался: GET http://h/x?token=err-secret&x=1",
		"msg", "обычный текст без секретов")
	l.With("password", "group-secret").Info("с группой", slog.Group("g", "apiKey", "nested-secret"))

	raw, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatalf("файл лога: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{"attr-secret", "url-secret", "err-secret", "group-secret", "nested-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("секрет %q попал в файл лога: %s", secret, text)
		}
	}
	if !strings.Contains(text, "обычный текст без секретов") {
		t.Errorf("обычный текст потерян: %s", text)
	}
	if !strings.Contains(text, "token=***") {
		t.Errorf("в файле нет маскировки URL-секрета: %s", text)
	}
	for _, e := range l.Recent(10) {
		blob, _ := json.Marshal(e.Attrs)
		for _, secret := range []string{"attr-secret", "url-secret", "err-secret", "group-secret", "nested-secret"} {
			if strings.Contains(string(blob), secret) {
				t.Errorf("секрет %q попал в кольцо: %s", secret, blob)
			}
		}
	}
}

func TestRedactTextKeepsHarmlessFields(t *testing.T) {
	cases := []struct{ in, want string }{
		{"http://h/x?token=abc&page=2", "http://h/x?token=***&page=2"},
		{"http://h/x?apiKey=abc", "http://h/x?apiKey=***"},
		{"monkey=banana", "monkey=banana"},
		{"нет секретов", "нет секретов"},
		{"?key=1&keyboard=2", "?key=***&keyboard=2"},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}

// Служба живёт месяцами: при смене суток файл должен переключаться сам, а старые
// логи — удаляться (раньше rotate/cleanupOld вызывались только из New).
func TestRotationHappensOnWrite(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir, KeepDays: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()
	l.Info("до полуночи")
	first := l.FilePath()

	// Сдвигаем «часы» логгера на сутки вперёд — как будто процесс пережил полночь.
	tomorrow := time.Now().AddDate(0, 0, 1)
	l.mu.Lock()
	l.now = func() time.Time { return tomorrow }
	l.mu.Unlock()
	l.Info("после полуночи")

	second := l.FilePath()
	if second == first {
		t.Fatalf("файл не переключился: %s", second)
	}
	if !strings.Contains(second, tomorrow.Format("2006-01-02")) {
		t.Fatalf("имя файла не за завтрашнюю дату: %s", second)
	}
	data, err := os.ReadFile(second)
	if err != nil || !strings.Contains(string(data), "после полуночи") {
		t.Fatalf("запись не попала в новый файл: %v, %q", err, data)
	}
	if data, err := os.ReadFile(first); err != nil || !strings.Contains(string(data), "до полуночи") {
		t.Fatalf("старый файл потерял запись: %v", err)
	}

	// Файл старше keepDays удаляется при ротации.
	old := filepath.Join(dir, "orc-2000-01-01.log")
	if err := os.WriteFile(old, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.now = func() time.Time { return tomorrow.AddDate(0, 0, 1) }
	l.mu.Unlock()
	l.Info("ещё день спустя")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("старый лог не удалён: %v", err)
	}
}
