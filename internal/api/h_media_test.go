package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/fsmedia"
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

// TestHeartbeatSwitchModeStopsHLS — решение switch_mode в heartbeat сразу
// гасит старый HLS-процесс пересобираемого потока: без этого два ffmpeg
// крутятся до ~45 с, пока клиент опционально не пришлёт stop (агент5 №21,
// P1-6). Проверяем фактическую остановку: файл жертвы из кэша сессии исчезает.
func TestHeartbeatSwitchModeStopsHLS(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = false
	reg := playback.NewRegistry(nil)
	sess := reg.New(playback.Session{Mode: playback.ModeRemux, SourceType: "file"})
	cache := t.TempDir()
	victimDir := filepath.Join(cache, sess.ID)
	if err := os.MkdirAll(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(victimDir, "keep.txt")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(&Deps{
		Cfg:      cfg,
		Registry: reg,
		HLS:      hls.New(cfg, nil, nil, execx.New(nil), nil, cache),
	})

	body := `{"positionSec":10,"bufferedSec":1,"droppedFrames":0,"state":"buffering"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/play/"+sess.ID+"/heartbeat", strings.NewReader(body))
	s.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"switch_mode"`) {
		t.Fatalf("ожидался switch_mode: %s", rec.Body.String())
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatalf("kэш сессии не вычищен — HLS.Stop не сработал (err=%v)", err)
	}
}

// TestConfigConcurrentReadersDuringPut — GET /config и GET /tv-profile
// параллельно с PUT /config: до Begin/End на читателях падало на
// `go test -race` (агент10 №26: maskedConfig/handleTVProfile vs handleConfigPut).
func TestConfigConcurrentReadersDuringPut(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = false
	cfg.Path = filepath.Join(t.TempDir(), "config.json")
	tmpRoot := t.TempDir()
	s := New(&Deps{Cfg: cfg, Files: fsmedia.New(cfg.Files, nil, nil)})

	body := `{"files":{"roots":["` + tmpRoot + `"]}}`
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				rec := httptest.NewRecorder()
				s.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
				rec2 := httptest.NewRecorder()
				s.handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/tv-profile", nil))
			}
		}()
	}
	for i := 0; i < 30; i++ {
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(body)))
	}
	close(stop)
	wg.Wait()
}
