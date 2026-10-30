package hls

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
)

func shortProxy(t *testing.T) (*Proxy, string) {
	t.Helper()
	dir := t.TempDir()
	cache := filepath.Join(dir, "hls")
	if err := os.MkdirAll(filepath.Join(cache, "s_7f3a"), 0o755); err != nil {
		t.Fatal(err)
	}
	return New(config.Default(), nil, nil, nil, nil, cache), filepath.Join(cache, "s_7f3a")
}

// Трёхсекундный клип даёт один сегмент и ENDLIST. Ожидание «двух сегментов»
// упиралось в таймаут, и клип не играл вовсе (ревью 2026-10-29, C15).
func TestWaitSegmentsAcceptsCompleteShortPlaylist(t *testing.T) {
	p, dir := shortProxy(t)
	if err := os.WriteFile(filepath.Join(dir, "seg-000000.ts"), []byte("seg"), 0o644); err != nil {
		t.Fatal(err)
	}
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:3.0,\nseg-000000.ts\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte(playlist), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.waitSegments(context.Background(), "s_7f3a", 2, time.Second); err != nil {
		t.Fatalf("короткий клип не признан готовым: %v", err)
	}
}

// Незавершённый старт (один сегмент, без ENDLIST) по-прежнему «ещё не готов».
func TestWaitSegmentsStillWaitsWithoutEndlist(t *testing.T) {
	p, dir := shortProxy(t)
	if err := os.WriteFile(filepath.Join(dir, "seg-000000.ts"), []byte("seg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte("#EXTM3U\n#EXTINF:4.0,\nseg-000000.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := p.waitSegments(context.Background(), "s_7f3a", 2, 300*time.Millisecond)
	if !errors.Is(err, ErrSegmentNotReady) {
		t.Fatalf("незавершённый плейлист: %v, ожидалась ErrSegmentNotReady", err)
	}
}

// Пустой каталог — тоже не готов (нет ни сегмента, ни плейлиста).
func TestWaitSegmentsEmptyDir(t *testing.T) {
	p, _ := shortProxy(t)
	if err := p.waitSegments(context.Background(), "s_7f3a", 2, 300*time.Millisecond); !errors.Is(err, ErrSegmentNotReady) {
		t.Fatalf("пустой каталог: %v, ожидалась ErrSegmentNotReady", err)
	}
}
