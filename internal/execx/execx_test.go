package execx

import (
	"context"
	"runtime"
	"testing"
	"time"
)

// Параллельные процессы с разными Key должны уживаться (ревью 8, R9-39).
// Раньше ключом было имя программы: вторая ffmpeg-сессия получала «уже запущен».
func TestDistinctKeysRunInParallel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("тест использует /bin/sh")
	}
	s := New(nil)
	defer s.StopAll(time.Second)
	ctx := context.Background()
	mk := func(key string) Cmd {
		return Cmd{Name: "sh", Path: "/bin/sh", Args: []string{"-c", "sleep 5"}, Key: key}
	}
	if _, err := s.Start(ctx, mk("s_a")); err != nil {
		t.Fatalf("первый процесс: %v", err)
	}
	if _, err := s.Start(ctx, mk("s_b")); err != nil {
		t.Fatalf("второй процесс с другим ключом: %v", err)
	}
	if _, err := s.Start(ctx, mk("s_a")); err == nil {
		t.Fatal("повторный запуск с тем же ключом должен быть отклонён")
	}
}
