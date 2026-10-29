package store

import (
	"context"
	"path/filepath"
	"testing"
)

// TestSaveProgressKeepsPositionOnZero — запрос с нулевой позицией не должен
// затирать сохранённую позицию.
//
// Регрессия (ревью 1 M2 / 9 R9-05, rev/2.md X-8): UPDATE писал position_sec
// безусловно, и любой progress/stop с positionSec=0 (клиент не знает позицию)
// обнулял её — «Продолжить» предлагало начать с нуля.
func TestSaveProgressKeepsPositionOnZero(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	const session = "s_test"
	if err := st.Playback.Start(ctx, Playback{MediaItemID: "m_1", MediaSourceID: "f_1",
		Session: session, Mode: "direct", PositionSec: 0}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := st.Playback.SaveProgress(ctx, session, 120, 3600); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	p, err := st.Playback.Session(ctx, session)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if p.PositionSec != 120 {
		t.Fatalf("позиция %v, ожидалось 120", p.PositionSec)
	}

	// Нулевая позиция (клиент её не знает) — сохранённое значение не трогаем.
	if err := st.Playback.SaveProgress(ctx, session, 0, 0); err != nil {
		t.Fatalf("SaveProgress(0): %v", err)
	}
	p, err = st.Playback.Session(ctx, session)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if p.PositionSec != 120 {
		t.Fatalf("позиция затёрта нулем: %v (ожидалось 120)", p.PositionSec)
	}
	if p.DurationSec != 3600 {
		t.Fatalf("длительность затёрта: %v (ожидалось 3600)", p.DurationSec)
	}

	// Ненулевая позиция — обновляется как прежде.
	if err := st.Playback.SaveProgress(ctx, session, 300, 3600); err != nil {
		t.Fatalf("SaveProgress(300): %v", err)
	}
	p, _ = st.Playback.Session(ctx, session)
	if p.PositionSec != 300 {
		t.Fatalf("позиция %v, ожидалось 300", p.PositionSec)
	}
}

// TestSaveProgressCreatesOrphanRow — позиция не теряется, даже если orc
// перезапустился: создаётся «сиротская» строка (docs/08 §5).
func TestSaveProgressCreatesOrphanRow(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	const session = "s_orphan"
	if err := st.Playback.SaveProgress(ctx, session, 42, 100); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	p, err := st.Playback.Session(ctx, session)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if p.PositionSec != 42 {
		t.Fatalf("позиция %v, ожидалось 42", p.PositionSec)
	}
}
