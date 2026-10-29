package store

import (
	"testing"
	"time"
)

// TestDedupeContinue — «Продолжить» обязан давать ровно одну запись на фильм.
// В БД время с точностью до секунды, поэтому две сессии одного фильма в одну
// секунду раньше проходили условие «started_at = MAX(started_at)» обе, и фильм
// мог открыться с чужой позиции (находка 11).
func TestDedupeContinue(t *testing.T) {
	t0 := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	rows := []Playback{
		{ID: "p_1", MediaItemID: "m_film", PositionSec: 900, StartedAt: t0},
		{ID: "p_2", MediaItemID: "m_film", PositionSec: 600, StartedAt: t0}, // та же секунда
		{ID: "p_3", MediaItemID: "m_other", PositionSec: 120, StartedAt: t0.Add(-time.Minute)},
		{ID: "p_4", MediaItemID: "m_third", PositionSec: 300, StartedAt: t0.Add(-2 * time.Minute)},
	}
	got := dedupeContinue(rows, 10)
	if len(got) != 3 {
		t.Fatalf("получено %d записей, ожидалось 3: %+v", len(got), got)
	}
	// Побеждает первая в порядке «свежие сверху» — именно её выбрал SQL.
	if got[0].ID != "p_1" || got[0].PositionSec != 900 {
		t.Errorf("для фильма выбрана %s (%.0f с), ожидалась p_1 (900 с)", got[0].ID, got[0].PositionSec)
	}
	// Порядок фильмов сохраняется (свежие сверху), а не пересортировывается.
	if got[1].MediaItemID != "m_other" || got[2].MediaItemID != "m_third" {
		t.Errorf("порядок нарушен: %+v", got)
	}
	// limit соблюдается и применяется после отсева дублей.
	if n := len(dedupeContinue(rows, 2)); n != 2 {
		t.Errorf("limit=2 → %d записей", n)
	}
	if n := len(dedupeContinue(nil, 5)); n != 0 {
		t.Errorf("пустой вход → %d записей", n)
	}
}

// TestContinueScanLimit — запрос к БД просит запас строк, но не больше 200:
// иначе «Продолжить» с limit=50 вычитывал бы пол-таблицы истории.
func TestContinueScanLimit(t *testing.T) {
	cases := map[int]int{-5: 80, 1: 4, 20: 80, 50: 200, 100: 200}
	for in, want := range cases {
		if got := continueScanLimit(in); got != want {
			t.Errorf("continueScanLimit(%d) = %d, ожидалось %d", in, got, want)
		}
	}
}
