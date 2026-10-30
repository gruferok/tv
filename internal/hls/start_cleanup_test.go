package hls

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/playback"
)

func TestStopRejectsSessionTraversal(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	parent := filepath.Dir(cacheDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(parent, "keep.db")
	if err := os.WriteFile(sentinel, []byte("important"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &Proxy{cacheDir: cacheDir}
	for _, id := range []string{"..", "../..", `..\\..`, filepath.Join(root, "outside")} {
		p.Stop(id)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("Stop removed data outside HLS cache: %v", err)
	}
}

func TestStartFailureStopsAndCleansLocalProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test ffmpeg stub uses /bin/sh")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "ffmpeg-stub.sh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(source, []byte("input"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.FFmpeg.Path = stub
	cfg.Playback.PlayTimeoutSec = 2
	cacheDir := filepath.Join(dir, "cache")
	sup := execx.New(nil)
	p := New(cfg, nil, playback.NewRegistry(nil), sup, nil, cacheDir)
	session := &playback.Session{ID: "failed-start", SourceType: "file", Mode: playback.ModeRemux}
	if err := p.Start(context.Background(), session, LocalSource{Path: source}); err == nil {
		t.Fatal("Start succeeded despite ffmpeg exiting before creating segments")
	}
	if _, ok := p.procs[session.ID]; ok {
		t.Fatal("failed Start left a process in HLS registry")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, session.ID)); !os.IsNotExist(err) {
		t.Fatalf("failed Start left session cache: stat err=%v", err)
	}
	deadline := time.Now().Add(time.Second)
	for len(p.slots) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(p.slots) != 0 {
		t.Fatal("failed Start did not release the ffmpeg concurrency slot")
	}
}
