package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSaveProgressZeroDoesNotErasePosition(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Playback.Start(ctx, Playback{MediaItemID: "movie", Session: "session", PositionSec: 120}); err != nil {
		t.Fatal(err)
	}
	if err := s.Playback.SaveProgress(ctx, "session", 0, 0); err != nil {
		t.Fatal(err)
	}
	got, err := s.Playback.Session(ctx, "session")
	if err != nil {
		t.Fatal(err)
	}
	if got.PositionSec != 120 {
		t.Fatalf("zero progress reset position to %v", got.PositionSec)
	}
}
