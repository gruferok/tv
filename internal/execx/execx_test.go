package execx

import (
	"context"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// testShell — путь к sh для POSIX-тестов; на системах без sh тесты пропускаются.
func testShell(t *testing.T) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh не найден — пропускаем")
	}
	return sh
}

// TestStartDuplicateAndLimit — дубль ключа и лимит по бинарю при разных ключах
// (R7-3, аг.1 H2): два ключа ffmpeg-<сессия> живут параллельно, лимит ставит
// предел именно числу процессов бинаря.
func TestStartDuplicateAndLimit(t *testing.T) {
	sh := testShell(t)
	ctx := context.Background()
	s := New(nil)
	defer s.StopAll(100 * time.Millisecond)

	p1, err := s.Start(ctx, Cmd{Name: "sh", Path: sh, Key: "ffmpeg-a", Args: []string{"-c", "exec sleep 30"}, LogPath: filepath.Join(t.TempDir(), "p.log")})
	if err != nil {
		t.Fatalf("Start(a): %v", err)
	}
	defer p1.Stop(100 * time.Millisecond)

	if _, err := s.Start(ctx, Cmd{Name: "sh", Path: sh, Key: "ffmpeg-a", Args: []string{"-c", "exec sleep 30"}, LogPath: filepath.Join(t.TempDir(), "p.log")}); err == nil {
		t.Fatal("дубль ключа обязан отклоняться")
	}

	p2, err := s.Start(ctx, Cmd{Name: "sh", Path: sh, Key: "ffmpeg-b", Args: []string{"-c", "exec sleep 30"}, LogPath: filepath.Join(t.TempDir(), "p.log")})
	if err != nil {
		t.Fatalf("Start(b): %v", err)
	}
	defer p2.Stop(100 * time.Millisecond)

	s.SetLimit("sh", 2)
	if _, err := s.Start(ctx, Cmd{Name: "sh", Path: sh, Key: "ffmpeg-c", Args: []string{"-c", "exec sleep 30"}, LogPath: filepath.Join(t.TempDir(), "p.log")}); err == nil {
		t.Fatal("лимит одновременных sh обязан срабатывать")
	}

	// После завершения одного процесса ключ освобождается и лимит падает.
	p2.Stop(100 * time.Millisecond)
	<-p2.Done()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := s.Start(ctx, Cmd{Name: "sh", Path: sh, Key: "ffmpeg-c", Args: []string{"-c", "exec sleep 30"}, LogPath: filepath.Join(t.TempDir(), "p.log")}); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ключ c так и не освободился")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestStartConcurrentSameKey — одновременные Start на один ключ: ровно один
// успех, остальные — дубль (атомарность проверки и регистрации, аг.1 H2).
func TestStartConcurrentSameKey(t *testing.T) {
	sh := testShell(t)
	s := New(nil)
	defer s.StopAll(100 * time.Millisecond)

	raceLog := filepath.Join(t.TempDir(), "race.log")
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Start(context.Background(),
				Cmd{Name: "sh", Path: sh, Key: "ffmpeg-race", Args: []string{"-c", "exec sleep 30"}, LogPath: raceLog})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("успешных стартов = %d, ожидался ровно 1", ok)
	}
	// Подчистить.
	s.mu.Lock()
	p := s.procs["ffmpeg-race"]
	s.mu.Unlock()
	if p != nil {
		p.Stop(100 * time.Millisecond)
	}
}
