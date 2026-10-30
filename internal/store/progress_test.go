package store

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openProgressTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "progress.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSaveProgressDoesNotZeroPositionAndCreatesOneOrphan(t *testing.T) {
	ctx := context.Background()
	st := openProgressTestStore(t)
	_, err := st.DB.ExecContext(ctx, `
INSERT INTO playback(id,media_item_id,media_source_id,session,mode,started_at,position_sec,duration_sec)
VALUES('p_existing','m','f','s_existing','direct',?,?,?)`, nowISO(), 120, 300)
	if err != nil {
		t.Fatalf("insert existing playback: %v", err)
	}
	if err := st.Playback.SaveProgress(ctx, "s_existing", 0, 0); err != nil {
		t.Fatalf("save zero progress: %v", err)
	}
	got, err := st.Playback.Session(ctx, "s_existing")
	if err != nil {
		t.Fatalf("read existing playback: %v", err)
	}
	if got.PositionSec != 120 || got.DurationSec != 300 {
		t.Fatalf("zero progress erased known position/duration: %+v", got)
	}

	const workers = 20
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := st.Playback.SaveProgress(ctx, "s_orphan", float64(i+1), 600); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent orphan progress: %v", err)
	}
	var count int
	if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM playback WHERE session=?`, "s_orphan").Scan(&count); err != nil {
		t.Fatalf("count orphan rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("concurrent progress created %d rows for one session, want 1", count)
	}
}

func TestPlaybackSessionIndexAndOrphanRetention(t *testing.T) {
	ctx := context.Background()
	st := openProgressTestStore(t)
	rows, err := st.DB.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT id FROM playback WHERE session=? LIMIT 1`, "s")
	if err != nil {
		t.Fatalf("explain session lookup: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("query plan rows: %v", err)
	}
	if !strings.Contains(strings.Join(details, " "), "idx_playback_session") {
		t.Fatalf("session lookup does not use dedicated index: %v", details)
	}

	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	old := iso(cutoff.Add(-time.Hour))
	if _, err := st.DB.ExecContext(ctx, `
INSERT INTO playback(id,media_item_id,media_source_id,session,mode,started_at,position_sec,duration_sec)
VALUES('orphan-old','','','s_old','',?,25,100),
      ('history-old','m','f','s_history','',?,50,100)`, old, old); err != nil {
		t.Fatalf("insert retention fixtures: %v", err)
	}
	removed, err := st.Playback.PruneOrphans(ctx, cutoff)
	if err != nil {
		t.Fatalf("prune orphans: %v", err)
	}
	if removed != 1 {
		t.Fatalf("pruned %d orphan rows, want 1", removed)
	}
	if _, err := st.Playback.Session(ctx, "s_old"); err != ErrNotFound {
		t.Fatalf("old orphan remains: err=%v", err)
	}
	if _, err := st.Playback.Session(ctx, "s_history"); err != nil {
		t.Fatalf("linked viewing history was pruned: %v", err)
	}
}
