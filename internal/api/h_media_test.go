package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

// TestHandlePlayStopRejectsTraversal — PathValue отдаёт сегмент уже
// декодированным: «..%2f..%2fvictim» превращается в «../../victim» и раньше
// уходил в HLS.Stop → os.RemoveAll за пределами кэша (R7-1, аг.8 §3.1).
// Проверяем сквозняком через mux: именно так путь доходит и в проде.
func TestHandlePlayStopRejectsTraversal(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = false // httptest ходит с документационного «192.0.2.1»
	s := New(&Deps{Cfg: cfg})

	bad := []string{
		"/api/v1/play/..%2f..%2fvictim/stop",
		"/api/v1/play/%2e%2e/stop",
		"/api/v1/play/x%2fy/stop",
	}
	for _, target := range bad {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, target, nil)
		s.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s → %d, ожидался 400; тело: %s", target, rec.Code, rec.Body.String())
		}
	}

	// Легитимный идентификатор проходит дальше (HLS/Registry/Store в Deps
	// отсутствуют — до 204 без побочных действий).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/play/s_0badc0de/stop", nil)
	s.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Errorf("POST /api/v1/play/s_0badc0de/stop → %d, ожидался 204; тело: %s",
			rec.Code, rec.Body.String())
	}
}
