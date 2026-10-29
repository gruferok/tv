package execx

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stubProc пишет исполняемый скрипт, который живёт до сигнала.
func stubProc(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("скрипт-заглушка пишется под sh")
	}
	path := filepath.Join(t.TempDir(), "sleep.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntrap 'exit 0' TERM INT\nwhile :; do sleep 1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Проверка ключа и регистрация процесса должны быть атомарными: иначе два
// параллельных вызова запускают два процесса, а в реестре остаётся один
// (ревью 2026-10-29, C06).
func TestStartIsAtomicPerKey(t *testing.T) {
	exe := stubProc(t)
	sup := New(nil)
	defer sup.StopAll(2 * time.Second)

	const n = 30
	var started int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := sup.Start(context.Background(), Cmd{Name: "sleep", Path: exe})
			if err == nil {
				atomic.AddInt32(&started, 1)
				_ = p
				return
			}
			if p != nil {
				t.Errorf("при ошибке процесс не должен возвращаться: %v", p)
			}
		}()
	}
	wg.Wait()
	if started != 1 {
		t.Fatalf("успешно стартовали %d из %d вызовов — ключ не защищён", started, n)
	}
	proc, ok := sup.Get("sleep")
	if !ok || !proc.Running() {
		t.Fatal("единственный запущенный процесс не зарегистрирован")
	}
}

// Завершившийся процесс снимает свою запись — иначе Get отдаёт мёртвый процесс,
// а StopAll/лимиты считают его живым.
func TestFinishedProcessRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	exe := filepath.Join(t.TempDir(), "quick.sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sup := New(nil)
	p, err := sup.Start(context.Background(), Cmd{Name: "quick", Path: exe})
	if err != nil {
		t.Fatalf("старт: %v", err)
	}
	_ = p.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := sup.Get("quick"); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("запись о завершившемся процессе осталась в реестре")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
