package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/log"
)

// C24 (rev/10-consensus.md, «tail до фильтра уровня»): параметр tail обязан
// применяться ПОСЛЕ фильтра level, а не до него. До правки
// /api/v1/logs?tail=3&level=warn искал warn только среди последних 3 записей
// кольцевого буфера (Recent(tail) вызывался до фильтра) и отвечал пустым
// списком, хотя warn в журнале есть. После правки возвращаются последние
// tail записей заданного уровня из всего кольца.
func TestHandleLogsTailAfterLevelFilter(t *testing.T) {
	dir := t.TempDir()
	lg, err := log.New(log.Options{Level: "info", Dir: dir, Component: "test"})
	if err != nil {
		t.Fatalf("log.New: %v", err)
	}
	defer func() { _ = lg.Close() }()

	// Три warn в начале кольца, затем десять info — хвост целиком «info».
	for i := 0; i < 3; i++ {
		lg.Warn("предупреждение", "n", i)
	}
	for i := 0; i < 10; i++ {
		lg.Info("инфо", "n", i)
	}

	srv := New(&Deps{Cfg: config.Default(), Log: lg})
	get := func(query string) []LogEntryDTO {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/logs?"+query, nil)
		rec := httptest.NewRecorder()
		srv.handleLogs(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, хочу 200", query, rec.Code)
		}
		var resp struct {
			Entries []LogEntryDTO `json:"entries"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: json: %v", query, err)
		}
		return resp.Entries
	}

	// 1) Фильтр по уровню: последние 3 warn из всего кольца, а не «warn среди
	//    последних 3 записей».
	entries := get("tail=3&level=warn")
	if len(entries) != 3 {
		t.Fatalf("tail=3&level=warn: записей = %d, хочу 3 (tail применён до фильтра level)", len(entries))
	}
	for _, e := range entries {
		if !strings.EqualFold(e.Level, "warn") {
			t.Fatalf("tail=3&level=warn: level = %q, хочу warn", e.Level)
		}
	}

	// 2) tail остаётся потолком: tail=2&level=warn — ровно 2 записи.
	entries = get("tail=2&level=warn")
	if len(entries) != 2 {
		t.Fatalf("tail=2&level=warn: записей = %d, хочу 2", len(entries))
	}

	// 3) Без фильтра поведение прежнее: последние tail записей (хвост — info).
	entries = get("tail=3")
	if len(entries) != 3 {
		t.Fatalf("tail=3: записей = %d, хочу 3", len(entries))
	}
	for _, e := range entries {
		if !strings.EqualFold(e.Level, "info") {
			t.Fatalf("tail=3: level = %q, хочу info (хвост журнала)", e.Level)
		}
	}

	// 4) Неизвестный уровень — пустой список (фильтр не «протекает»).
	if entries = get("tail=10&level=error"); len(entries) != 0 {
		t.Fatalf("tail=10&level=error: записей = %d, хочу 0", len(entries))
	}
}
