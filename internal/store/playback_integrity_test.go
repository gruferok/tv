package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// C17: «Продолжить» выбирал запись через p.started_at = MAX(started_at), а
// started_at хранится с точностью до секунды. Две сессии одного фильма в одну
// секунду давали либо дубль, либо потерю записи.
func TestContinueOneRowPerItemOnEqualTimestamps(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	at := time.Date(2026, 10, 29, 20, 0, 0, 0, time.UTC)
	sessions := []Playback{
		{ID: "p_a", MediaItemID: "m_1", Session: "s_1", Mode: "direct", StartedAt: at, PositionSec: 120, DurationSec: 6000},
		{ID: "p_b", MediaItemID: "m_1", Session: "s_2", Mode: "remux", StartedAt: at, PositionSec: 300, DurationSec: 6000},
		{ID: "p_c", MediaItemID: "m_2", Session: "s_3", Mode: "direct", StartedAt: at, PositionSec: 90, DurationSec: 3600},
	}
	for _, p := range sessions {
		if err := st.Playback.Start(ctx, p); err != nil {
			t.Fatalf("Start(%s): %v", p.ID, err)
		}
	}
	items, err := st.Playback.Continue(ctx, 10)
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("записей %d, ожидалось 2 (по одной на фильм): %+v", len(items), items)
	}
	seen := map[string]string{}
	for _, it := range items {
		if prev, ok := seen[it.MediaItemID]; ok {
			t.Fatalf("фильм %s показан дважды: %s и %s", it.MediaItemID, prev, it.ID)
		}
		seen[it.MediaItemID] = it.ID
	}
	/* При равном времени выбирается запись с большим id (детерминированно),
	   а не случайная строка группы. */
	if seen["m_1"] != "p_b" {
		t.Fatalf("для m_1 выбрана %s, ожидалась p_b (последняя по id при равном времени)", seen["m_1"])
	}
}

// C17: сообщение AVPlay с кавычкой и переводом строки ломало errors_json —
// история переставала разбираться целиком.
func TestAddErrorEscapesJSON(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	if err := st.Playback.Start(ctx, Playback{ID: "p_err", MediaItemID: "m_1", Session: "s_err"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	/* Управляющий символ \x01 — именно на нём Go-экранирование (%q) даёт
	   невалидный для JSON «\x01», тогда как encoding/json пишет «\u0001». */
	nasty := "Ошибка \"AVPlay\":\nстрока\\слэш\tи юникод «ё» \x01 конец"
	if err := st.Playback.AddError(ctx, "s_err", "PLAYER_ERROR_UNKNOWN", nasty); err != nil {
		t.Fatalf("AddError: %v", err)
	}
	if err := st.Playback.AddError(ctx, "s_err", "PLAYER_ERROR_UNKNOWN", "вторая"); err != nil {
		t.Fatalf("AddError 2: %v", err)
	}
	got, err := st.Playback.Session(ctx, "s_err")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	var entries []map[string]string
	if err := json.Unmarshal([]byte(got.ErrorsJSON), &entries); err != nil {
		t.Fatalf("errors_json не разбирается как JSON: %v (%s)", err, got.ErrorsJSON)
	}
	if len(entries) != 2 || entries[0]["message"] != nasty {
		t.Fatalf("ошибки записаны неверно: %+v", entries)
	}
	if _, err := time.Parse(time.RFC3339Nano, entries[1]["ts"]); err != nil {
		t.Fatalf("ts не RFC3339: %v (%q)", err, entries[1]["ts"])
	}
}

// C17: повторный Finish (поздний /stop) уточняет позицию, но не перетирает
// время завершения и не «переоткрывает» запись.
func TestFinishIsIdempotentButUpdatesPosition(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	if err := st.Playback.Start(ctx, Playback{ID: "p_fin", MediaItemID: "m_1", Session: "s_fin", PositionSec: 0, DurationSec: 3600}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := st.Playback.Finish(ctx, "s_fin", 0, 0); err != nil {
		t.Fatalf("Finish(0): %v", err)
	}
	first, err := st.Playback.Session(ctx, "s_fin")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if first.EndedAt == nil {
		t.Fatalf("после Finish ended_at не выставлен")
	}
	if first.PositionSec != 0 {
		t.Fatalf("позиция %v, ожидался 0", first.PositionSec)
	}
	if err := st.Playback.Finish(ctx, "s_fin", 1875, 12); err != nil {
		t.Fatalf("Finish(1875): %v", err)
	}
	second, err := st.Playback.Session(ctx, "s_fin")
	if err != nil {
		t.Fatalf("Session 2: %v", err)
	}
	if second.PositionSec != 1875 || second.DroppedFrames != 12 {
		t.Fatalf("поздний Finish не уточнил позицию: pos=%v dropped=%d", second.PositionSec, second.DroppedFrames)
	}
	if second.EndedAt == nil || !second.EndedAt.Equal(*first.EndedAt) {
		t.Fatalf("время завершения перезаписано: %v → %v", first.EndedAt, second.EndedAt)
	}
}

// C17: открытая сессия не должна иметь EndedAt (в JSON поле отсутствует).
func TestOpenSessionHasNilEndedAt(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	if err := st.Playback.Start(ctx, Playback{ID: "p_open", MediaItemID: "m_1", Session: "s_open", PositionSec: 45}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, err := st.Playback.Session(ctx, "s_open")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.EndedAt != nil {
		t.Fatalf("у открытой сессии EndedAt=%v, ожидался nil", got.EndedAt)
	}
	items, err := st.Playback.Continue(ctx, 5)
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if len(items) != 1 || items[0].EndedAt != nil {
		t.Fatalf("Continue вернул %+v", items)
	}
}

// C17: с 4 случайными байтами ID повторялись на десятках тысяч объектов;
// теперь 128 бит. Проверяем длину/формат и отсутствие повторов на 20k вызовов.
func TestNewIDHas128BitsAndIsUnique(t *testing.T) {
	seen := make(map[string]bool, 20000)
	for i := 0; i < 20000; i++ {
		id := NewID("m")
		if !strings.HasPrefix(id, "m_") {
			t.Fatalf("нет префикса: %q", id)
		}
		hexPart := strings.TrimPrefix(id, "m_")
		if len(hexPart) != 32 {
			t.Fatalf("длина хвоста %d, ожидалось 32 hex-символа (128 бит): %q", len(hexPart), id)
		}
		for _, r := range hexPart {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				t.Fatalf("не hex: %q", id)
			}
		}
		if seen[id] {
			t.Fatalf("повтор ID за 20 000 вызовов: %q", id)
		}
		seen[id] = true
	}
}
