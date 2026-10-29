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

// TorrServer отдаёт вложенные пути (seg/1.m4s, subs/ru.m3u8, init.mp4), а маршрут
// принимал один {file}: такой запрос получал 404, и fMP4/вложенные сегменты не
// играли (ревью 2026-10-29, C07).
func TestHLSRouteServesNestedSegment(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	own := filepath.Join(cacheDir, "s_7f3a", "seg")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "1.m4s"), []byte("segment"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Path = filepath.Join(root, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	reg := playback.NewRegistry(nil)
	reg.New(playback.Session{ID: "s_7f3a", SourceType: "file", Mode: playback.ModeRemux})
	srv := New(&Deps{Cfg: cfg, Registry: reg, HLS: hls.New(cfg, nil, reg, nil, nil, cacheDir)})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_7f3a/seg/1.m4s", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("вложенный сегмент: код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "segment" {
		t.Fatalf("тело = %q", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("Content-Type = %q", ct)
	}

	// Обход каталога через имя файла — 400, а не 404/200.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_7f3a/%2e%2e/%2e%2e/data/library.db", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("обход через имя файла: код %d, ожидался 400 (тело: %s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "library.db") && rec.Code == http.StatusOK {
		t.Fatal("данные за пределами кэша отданы клиенту")
	}
}
