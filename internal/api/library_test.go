package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// C17: у открытой сессии поля endedAt в ответе быть не должно. С `time.Time`
// тег omitempty не работает (нулевое время — не «пустое значение» для
// encoding/json), и клиент получал «0001-01-01T00:00:00Z», то есть считал
// незакрытый просмотр закрытым.
func TestLibraryItemOmitsEndedAtForOpenSession(t *testing.T) {
	item := LibraryItem{
		MediaID:     "m_1",
		Session:     "s_7f3a",
		PositionSec: 120,
		StartedAt:   time.Date(2026, 10, 29, 20, 0, 0, 0, time.UTC),
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), "endedAt") {
		t.Fatalf("у открытой сессии в JSON есть endedAt: %s", body)
	}
	if !strings.Contains(string(body), `"startedAt":"2026-10-29T20:00:00Z"`) {
		t.Fatalf("startedAt потерялся: %s", body)
	}
}

// Закрытая сессия, наоборот, обязана отдавать endedAt.
func TestLibraryItemKeepsEndedAtForClosedSession(t *testing.T) {
	ended := time.Date(2026, 10, 29, 21, 30, 0, 0, time.UTC)
	item := LibraryItem{
		MediaID:   "m_1",
		StartedAt: time.Date(2026, 10, 29, 20, 0, 0, 0, time.UTC),
		EndedAt:   &ended,
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(body), `"endedAt":"2026-10-29T21:30:00Z"`) {
		t.Fatalf("endedAt закрытой сессии не отдан: %s", body)
	}
}
