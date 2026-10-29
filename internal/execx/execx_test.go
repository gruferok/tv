package execx

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeProgram — «программа», которая живёт заданное число секунд.
func fakeProgram(t *testing.T, dir, name string, seconds int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nsleep " + itoa(seconds) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("не создать %s: %v", path, err)
	}
	return path
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

// TestSupervisorAllowsParallelInstancesWithDistinctKeys — реестр супервизора
// различает экземпляры одного имени по ключу.
//
// Регрессия (ревью 4 §2 / 5 §24, rev/2.md X-7): все HLS-сессии запускают
// «ffmpeg» и делили один ключ в реестре, поэтому вторая сессия получала
// «execx: ffmpeg уже запущен» — параллельное воспроизведение было невозможно.
func TestSupervisorAllowsParallelInstancesWithDistinctKeys(t *testing.T) {
	dir := t.TempDir()
	bin := fakeProgram(t, dir, "prog", 30)
	sup := New(nil)

	p1, err := sup.Start(context.Background(), Cmd{Name: "prog", Key: "s_1", Path: bin})
	if err != nil {
		t.Fatalf("первый запуск: %v", err)
	}
	defer func() { _ = p1.Stop(time.Second) }()

	p2, err := sup.Start(context.Background(), Cmd{Name: "prog", Key: "s_2", Path: bin})
	if err != nil {
		t.Fatalf("второй запуск с другим ключом: %v", err)
	}
	defer func() { _ = p2.Stop(time.Second) }()

	if p1.PID() == p2.PID() {
		t.Fatal("процессы с разными ключами получили один pid")
	}
	// Тот же ключ — отказ (защита от дублей).
	if _, err := sup.Start(context.Background(), Cmd{Name: "prog", Key: "s_1", Path: bin}); err == nil {
		t.Fatal("повторный запуск с тем же ключом должен быть отклонён")
	}
	// Реестр хранит оба процесса.
	for _, key := range []string{"s_1", "s_2"} {
		if _, ok := sup.Get(key); !ok {
			t.Fatalf("процесс %s не найден в реестре", key)
		}
	}
}

// TestSupervisorKeepsOneInstancePerNameWithoutKey — без ключа поведение прежнее:
// один экземпляр на имя (torrserver, singbox так и должны работать).
func TestSupervisorKeepsOneInstancePerNameWithoutKey(t *testing.T) {
	dir := t.TempDir()
	bin := fakeProgram(t, dir, "prog", 30)
	sup := New(nil)

	p, err := sup.Start(context.Background(), Cmd{Name: "prog", Path: bin})
	if err != nil {
		t.Fatalf("первый запуск: %v", err)
	}
	defer func() { _ = p.Stop(time.Second) }()

	if _, err := sup.Start(context.Background(), Cmd{Name: "prog", Path: bin}); err == nil {
		t.Fatal("второй запуск без ключа должен быть отклонён")
	}
}
