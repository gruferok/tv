package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/log"
)

func TestHandleLogsFiltersLevelBeforeTail(t *testing.T) {
	logger, err := log.New(log.Options{Level: "debug", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("создать логгер: %v", err)
	}
	defer func() {
		if err := logger.Close(); err != nil {
			t.Errorf("закрыть логгер: %v", err)
		}
	}()

	// Ошибки редкие: последние пять записей в кольце — info, но в полном
	// кольце есть десять error. Фильтрация после Recent(5) ошибочно даст 0.
	for i := 0; i < 500; i++ {
		if i%50 == 0 {
			logger.Error(fmt.Sprintf("error-%03d", i))
		} else {
			logger.Info(fmt.Sprintf("info-%03d", i))
		}
	}

	srv := New(&Deps{Log: logger})
	request := func(query string) []LogEntryDTO {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/logs?"+query, nil)
		rec := httptest.NewRecorder()
		srv.handleLogs(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/logs?%s: status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var got struct {
			Entries []LogEntryDTO `json:"entries"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
		}
		return got.Entries
	}

	filtered := request("tail=5&level=error")
	if len(filtered) != 5 {
		t.Fatalf("tail=5&level=error вернул %d записей, ожидалось 5", len(filtered))
	}
	for i, want := range []string{"error-250", "error-300", "error-350", "error-400", "error-450"} {
		if !strings.EqualFold(filtered[i].Level, "ERROR") || filtered[i].Msg != want {
			t.Errorf("filtered[%d]=(%q,%q), ожидалось (ERROR,%q)", i, filtered[i].Level, filtered[i].Msg, want)
		}
	}

	// Без level сохраняется прежняя семантика: последние tail записей любого уровня.
	plain := request("tail=5")
	if len(plain) != 5 {
		t.Fatalf("tail=5 вернул %d записей, ожидалось 5", len(plain))
	}
	for i, want := range []string{"info-495", "info-496", "info-497", "info-498", "info-499"} {
		if plain[i].Msg != want {
			t.Errorf("plain[%d].Msg=%q, ожидалось %q", i, plain[i].Msg, want)
		}
	}
}
