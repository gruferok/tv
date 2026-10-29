package hls

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/playback"
)

// fakeFFmpeg — «ffmpeg», который ничего не пишет: сегменты не появятся, и старт
// провалится по таймауту ожидания.
func fakeFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\nsleep 60\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("не создать %s: %v", path, err)
	}
	return path
}

func testProxy(t *testing.T, dir string, maxConcurrent int) (*Proxy, *execx.Supervisor) {
	t.Helper()
	cfg := config.Default()
	cfg.FFmpeg.Path = fakeFFmpeg(t, dir)
	cfg.FFmpeg.MaxConcurrent = maxConcurrent
	cfg.Playback.PlayTimeoutSec = 1 // ждать сегменты будем недолго
	cfg.Log.Dir = filepath.Join(dir, "logs")
	sup := execx.New(nil)
	reg := playback.NewRegistry(nil)
	return New(cfg, nil, reg, sup, nil, filepath.Join(dir, "cache", "hls")), sup
}

// TestStartStopsFFmpegOnFailure — неудачный старт не должен оставлять ffmpeg живым.
//
// Регрессия (ревью 6 §4 / 10 §10-06, rev/2.md X-7): ошибка ожидания сегментов
// возвращалась из Start, но процесс ffmpeg оставался запущенным и занимал слот
// в супервизоре — следующая сессия получала «ffmpeg уже запущен».
func TestStartStopsFFmpegOnFailure(t *testing.T) {
	dir := t.TempDir()
	p, sup := testProxy(t, dir, 2)

	sess := &playback.Session{ID: "s_1", Mode: playback.ModeRemux}
	err := p.Start(context.Background(), sess, LocalSource{Path: filepath.Join(dir, "movie.mkv")})
	if err == nil {
		t.Fatal("старт без сегментов должен провалиться")
	}
	// Процесс должен быть остановлен и убран из реестров.
	p.mu.Lock()
	procs := len(p.procs)
	p.mu.Unlock()
	if procs != 0 {
		t.Fatalf("в реестре прокси осталось %d процессов", procs)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := sup.Get("s_1"); !ok {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("ffmpeg остался запущенным после неудачного старта")
}

// TestCheckConcurrencyLimit — одновременных перекодировок не больше
// ffmpeg.maxConcurrent (docs/06 §15).
func TestCheckConcurrencyLimit(t *testing.T) {
	dir := t.TempDir()
	p, _ := testProxy(t, dir, 1)

	// Имитируем одну занятую сессию.
	p.mu.Lock()
	p.procs["s_busy"] = &execx.Process{}
	p.mu.Unlock()

	if err := p.checkConcurrency(); err == nil {
		t.Fatal("при лимите 1 и одной занятой сессии старт должен быть отклонён")
	}
	// Лимит 2 — можно.
	p.cfg.FFmpeg.MaxConcurrent = 2
	if err := p.checkConcurrency(); err != nil {
		t.Fatalf("при лимите 2 старт должен быть разрешён: %v", err)
	}
}
