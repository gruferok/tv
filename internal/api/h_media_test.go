package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/hls"
	"orc/internal/playback"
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

// TestHLSFileRouteAllowsSubpath — маршрут {file...} ловит подкаталоги
// upstream-плейлиста (subs/ru.m3u8): раньше одно-segment {file} отдавал
// text/plain «404 page not found» до хендлера — GST-HLS был неработоспособен
// (R7-2). Здесь проверяем, что хендлер ДОСТИГНУТ: ответ — наш JSON («сессия»),
// а не текст мультиплексора.
func TestHLSFileRouteAllowsSubpath(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = false
	s := New(&Deps{Cfg: cfg, Registry: playback.NewRegistry(nil), HLS: &hls.Proxy{}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_1/subs/ru.m3u8", nil)
	s.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("код %d, ожидался 404; тело: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); strings.Contains(ct, "text/plain") {
		t.Fatalf("запрос не дошёл до хендлера (ответ мультиплексора): %q %s", ct, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "сессия") {
		t.Fatalf("ожидалась JSON-ошибка про сессию: %s", rec.Body.String())
	}
}
