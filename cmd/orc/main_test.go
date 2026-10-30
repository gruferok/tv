package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/playback"
	"orc/internal/store"
)

func TestReapSessionsFinishesPlaybackWithFinalProgress(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "playback.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	registry := playback.NewRegistry(nil)
	session := registry.New(playback.Session{
		ID: "s_stale", SourceType: "file", PositionSec: 91.5, Dropped: 4,
	})
	session.LastSeen = time.Now().Add(-time.Minute)
	if err := st.Playback.Start(ctx, store.Playback{
		Session: session.ID, PositionSec: 12, StartedAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("create playback: %v", err)
	}

	reapSessions(ctx, registry, nil, st, nil)
	got, err := st.Playback.Session(ctx, session.ID)
	if err != nil {
		t.Fatalf("read reaped playback: %v", err)
	}
	if got.EndedAt.IsZero() || got.PositionSec != 91.5 || got.DroppedFrames != 4 {
		t.Fatalf("reap did not persist final session state: %+v", got)
	}
	if _, ok := registry.Get(session.ID); ok {
		t.Fatal("reaped session remained in registry")
	}
}

func TestBootstrapConfigCanBeLoaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "orc.config.json")
	if err := bootstrapConfig(path); err != nil {
		t.Fatalf("bootstrapConfig: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("bootstrap did not persist config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load after bootstrap: %v", err)
	}
	if cfg.Auth.Token == "" {
		t.Fatal("bootstrapped config has no auth token")
	}
}
