package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func realStore(t *testing.T) *Store {
	t.Helper()
	drv := ""
	for _, d := range sql.Drivers() {
		if d == "sqlite" || d == "sqlite3" {
			drv = d
			break
		}
	}
	if drv == "" {
		t.Skip("SQLite-драйвер не зарегистрирован")
	}
	st, err := Open(filepath.Join(t.TempDir(), "data", "library.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Клиент присылает positionSec=0 при выключении экрана. Раньше UPDATE без
// условия обнулял сохранённую позицию, и «Продолжить просмотр» начинал фильм
// с начала (ревью 2026-10-29, C10).
func TestSaveProgressDoesNotZeroPosition(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	if err := st.Playback.Start(ctx, Playback{ID: "p_1", MediaItemID: "m_1", MediaSourceID: "f_1", Session: "s_7f3a", Mode: "remux", PositionSec: 100, DurationSec: 6000}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := st.Playback.SaveProgress(ctx, "s_7f3a", 0, 0); err != nil {
		t.Fatalf("SaveProgress(0): %v", err)
	}
	got, err := st.Playback.Session(ctx, "s_7f3a")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.PositionSec != 100 || got.DurationSec != 6000 {
		t.Fatalf("нулевой прогресс затёр позицию: pos=%v dur=%v", got.PositionSec, got.DurationSec)
	}
	if err := st.Playback.SaveProgress(ctx, "s_7f3a", 250, 0); err != nil {
		t.Fatalf("SaveProgress(250): %v", err)
	}
	if got, _ = st.Playback.Session(ctx, "s_7f3a"); got.PositionSec != 250 || got.DurationSec != 6000 {
		t.Fatalf("положительный прогресс не применён: pos=%v dur=%v", got.PositionSec, got.DurationSec)
	}
}

// Сессии нет в БД (orc перезапускался): «сиротская» запись создаётся ровно
// одна, а не на каждый /progress.
func TestSaveProgressCreatesSingleOrphan(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	for i := 1; i <= 5; i++ {
		if err := st.Playback.SaveProgress(ctx, "s_abcdef", float64(i*10), 0); err != nil {
			t.Fatalf("SaveProgress %d: %v", i, err)
		}
	}
	var n int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM playback WHERE session='s_abcdef'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("записей на сессию: %d, ожидалась 1", n)
	}
	got, err := st.Playback.Session(ctx, "s_abcdef")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.PositionSec != 50 {
		t.Fatalf("позиция сироты = %v, ожидалось 50", got.PositionSec)
	}
}

// Прогресс ищется по session на каждый /progress и heartbeat — индекс должен
// существовать (ревью 2026-10-29, C10).
func TestPlaybackHasSessionIndex(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	rows, err := st.DB.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT id FROM playback WHERE session=?`, "s_7f3a")
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			// В части драйверов колонка непустых значений иная — читаем мягко.
			continue
		}
		if containsFold(detail, "idx_playback_session") {
			found = true
		}
	}
	if !found {
		t.Fatal("запрос по session не использует индекс idx_playback_session")
	}
}

func containsFold(s, sub string) bool {
	if len(sub) > len(s) {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// Finish закрывает запись (ended_at), не обнуляя позицию; повторный вызов
// ничего не портит.
func TestFinishClosesSession(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	if err := st.Playback.Start(ctx, Playback{ID: "p_2", MediaItemID: "m_2", Session: "s_dupdup", PositionSec: 500}); err != nil {
		t.Fatal(err)
	}
	if err := st.Playback.Finish(ctx, "s_dupdup", 0, 3); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	got, err := st.Playback.Session(ctx, "s_dupdup")
	if err != nil {
		t.Fatal(err)
	}
	if got.EndedAt.IsZero() || got.PositionSec != 500 || got.DroppedFrames != 3 {
		t.Fatalf("запись закрыта неверно: ended=%v pos=%v dropped=%d", got.EndedAt, got.PositionSec, got.DroppedFrames)
	}
}

// Ретенция удаляет только «сиротские» записи; история просмотров остаётся.
func TestPruneOrphans(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	old := time.Now().UTC().AddDate(0, 0, -60)
	if err := st.Playback.Start(ctx, Playback{ID: "p_old", Session: "s_oldold", StartedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := st.Playback.Finish(ctx, "s_oldold", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.Playback.Start(ctx, Playback{ID: "p_real", MediaItemID: "m_3", Session: "s_realxx", StartedAt: old, PositionSec: 400}); err != nil {
		t.Fatal(err)
	}
	if err := st.Playback.Finish(ctx, "s_realxx", 0, 0); err != nil {
		t.Fatal(err)
	}
	n, err := st.Playback.PruneOrphans(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil {
		t.Fatalf("PruneOrphans: %v", err)
	}
	if n != 1 {
		t.Fatalf("удалено %d записей, ожидалась 1", n)
	}
	if _, err := st.Playback.Session(ctx, "s_oldold"); err == nil {
		t.Fatal("сирота не удалена")
	}
	if _, err := st.Playback.Session(ctx, "s_realxx"); err != nil {
		t.Fatalf("история просмотра удалена: %v", err)
	}
}
