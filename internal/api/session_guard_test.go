package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/hls"
	"orc/internal/playback"
)

// {session} приходит из URL и уходит в HLS.Stop → os.RemoveAll(cache/<id>).
// ServeMux декодирует %2F внутри значения параметра, поэтому без проверки формата
// "../../data" указывал на каталог данных orc. Тест воспроизводит именно это:
// маршрут совпадает, id декодируется, обработчик обязан ответить 400 и не трогать диск.
func TestPlayRoutesRejectTraversalSession(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(root, "data", "library.db")
	if err := os.WriteFile(victim, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(root, "config", "orc.config.json")
	cfg.Auth.Disabled = true // проверяем обработчик, а не авторизацию
	reg := playback.NewRegistry(nil)
	srv := New(&Deps{Cfg: cfg, Registry: reg, HLS: hls.New(cfg, nil, reg, nil, nil, cacheDir)})

	cases := []struct{ method, path string }{
		// Именно этот id даёт filepath.Join(cacheDir) → "data" и удаляет каталог данных.
		{http.MethodPost, "/api/v1/play/..%2F../stop"},
		{http.MethodPost, "/api/v1/play/..%2F..%2Fdata/stop"},
		{http.MethodPost, "/api/v1/play/..%2F..%2Fdata/heartbeat"},
		{http.MethodPost, "/api/v1/play/..%2F..%2Fdata/error"},
		{http.MethodGet, "/api/v1/hls/..%2F..%2Fdata/master.m3u8"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s: код %d, ожидался 400 (тело: %s)", c.method, c.path, rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(victim); err != nil {
			t.Fatalf("%s %s: данные за пределами кэша изменены: %v", c.method, c.path, err)
		}
	}

	// Проверка формата не должна ломать штатные запросы: корректный, но неизвестный
	// id отвергается как «сессия не найдена», а не как «некорректный id».
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_7f3a/master.m3u8", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("неизвестная сессия: код %d, ожидался 404", rec.Code)
	}
}
