package log

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Суточная ротация: запись после смены суток уходит в файл текущего дня, а
// файлы старше keepDays удаляются без перезапуска (ревью 8, S5).
func TestRotationOnWriteAfterDayChange(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir, KeepDays: 14})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	stale := filepath.Join(dir, "orc-2000-01-01.log")
	if err := os.WriteFile(stale, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Имитируем, что процесс работает со вчерашнего дня.
	l.fmu.Lock()
	l.day = "1999-12-31"
	l.fmu.Unlock()

	l.Info("после смены суток")

	today := time.Now().Format("2006-01-02")
	raw, err := os.ReadFile(filepath.Join(dir, "orc-"+today+".log"))
	if err != nil {
		t.Fatalf("файл за сегодня не создан: %v", err)
	}
	if !strings.Contains(string(raw), "после смены суток") {
		t.Fatalf("запись не попала в файл текущего дня:\n%s", raw)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("старый файл не удалён при ротации: %v", err)
	}
	if !strings.HasSuffix(l.FilePath(), "orc-"+today+".log") {
		t.Fatalf("FilePath = %s, ожидался файл за %s", l.FilePath(), today)
	}
}
