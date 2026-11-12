package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/playback"
	"orc/internal/store"
)

func TestReapAndFinalizeSessionsPersistPositionAndEndedAt(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	if err := st.Media.UpsertItem(ctx, store.MediaItem{ID: "m_1", Kind: "movie", Title: "Film", DurationSec: 3600}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{ID: "f_1", MediaItemID: "m_1", Type: "file", Path: "/tmp/film.mkv"}); err != nil {
		t.Fatal(err)
	}

	reg := playback.NewRegistry(nil)
	sExp := reg.New(playback.Session{ID: "s_aa001122", MediaID: "m_1", SourceID: "f_1"})
	sShut := reg.New(playback.Session{ID: "s_bb003344", MediaID: "m_1", SourceID: "f_1"})

	for _, s := range []*playback.Session{sExp, sShut} {
		if err := st.Playback.Start(ctx, store.Playback{
			MediaItemID: "m_1", MediaSourceID: "f_1", Session: s.ID, Mode: "direct",
			StartedAt: time.Now().UTC(), PositionSec: 0, DurationSec: 3600,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Сессии продвинулись по heartbeat, затем одна протухла, а вторая закрыта при shutdown.
	reg.Update(sExp.ID, func(x *playback.Session) {
		x.PositionSec = 615
		x.Dropped = 4
	})
	// Делаем sExp старше 30 с через нулевой TTL на одной сессии: чтобы не трогать приватное поле,
	// состарим через короткую паузу и ttl=5ms, освежив sShut.
	time.Sleep(15 * time.Millisecond)
	reg.Update(sShut.ID, func(x *playback.Session) {
		x.PositionSec = 1420
		x.Dropped = 2
	})

	if n := reapExpiredSessions(ctx, 10*time.Millisecond, reg, nil, st, nil); n != 1 {
		t.Fatalf("reapExpiredSessions закрыл %d сессий, ожидалась 1", n)
	}
	finalizeSessions(ctx, reg.Drain(), nil, st, nil)

	for _, want := range []struct {
		session string
		pos     float64
		dropped int
	}{
		{sExp.ID, 615, 4},
		{sShut.ID, 1420, 2},
	} {
		var endedAt string
		var pos float64
		var dropped int
		if err := st.DB.QueryRowContext(ctx,
			`SELECT COALESCE(ended_at,''), position_sec, dropped_frames FROM playback WHERE session=?`,
			want.session,
		).Scan(&endedAt, &pos, &dropped); err != nil {
			t.Fatalf("query session %s: %v", want.session, err)
		}
		if endedAt == "" || pos != want.pos || dropped != want.dropped {
			t.Fatalf("session %s: ended_at=%q pos=%v dropped=%d, ожидалось непустой ended_at, pos=%v, dropped=%d",
				want.session, endedAt, pos, dropped, want.pos, want.dropped)
		}
	}
}
