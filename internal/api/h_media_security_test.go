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

// TestPlayStopRejectsPathTraversal — POST /api/v1/play/{session}/stop не должен
// трогать файлы вне каталога кэша HLS.
//
// Регрессия (ревью агентов 7/8/10, X-1): ServeMux Go 1.22+ не канонизирует
// экранированный путь и декодирует «%2e%2e%2f» в «../» уже при подстановке в
// {session}. Идентификатор без проверки уходил в filepath.Join(cacheDir, session)
// → os.RemoveAll сносил каталог данных установки (вместе с library.db и конфигом).
func TestPlayStopRejectsPathTraversal(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "data", "cache", "hls")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("не создать каталог кэша: %v", err)
	}
	// Файлы-приманки: ни один из них не должен исчезнуть.
	sentinels := []string{
		filepath.Join(root, "data", "library.db"),
		filepath.Join(root, "config", "orc.config.json"),
		filepath.Join(root, "data", "cache", "hls", "s_ok"),
	}
	for _, p := range sentinels {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("не создать каталог для %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("не создать %s: %v", p, err)
		}
	}

	cfg := config.Default()
	reg := playback.NewRegistry(nil)
	srv := New(&Deps{Cfg: cfg, Registry: reg, HLS: hls.New(cfg, nil, reg, nil, nil, cache)})

	// Запросы с обходом каталога: и в процентном, и в «сыром» виде.
	attacks := []string{
		"/api/v1/play/%2e%2e%2f%2e%2e/stop",
		"/api/v1/play/%2e%2e/stop",
		"/api/v1/play/..%2F..%2F..%2Fconfig/stop",
		"/api/v1/play/%2e%2e%5c%2e%2e/stop",
	}
	for _, target := range attacks {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: код %d, ожидался 400 (идентификатор сессии не прошёл проверку)", target, rec.Code)
		}
	}
	for _, p := range sentinels {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("файл %s удалён или недоступен после атак: %v", p, err)
		}
	}
}

// TestPlayStopNormalSession — обычный идентификатор сессии принимается,
// ответ 204, а каталог сессии в кэше чистится (штатное поведение не сломано).
func TestPlayStopNormalSession(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "data", "cache", "hls")
	sessionDir := filepath.Join(cache, "s_abc12345")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("не создать каталог сессии: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "seg0.ts"), []byte("x"), 0o644); err != nil {
		t.Fatalf("не создать сегмент: %v", err)
	}

	cfg := config.Default()
	reg := playback.NewRegistry(nil)
	srv := New(&Deps{Cfg: cfg, Registry: reg, HLS: hls.New(cfg, nil, reg, nil, nil, cache)})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/play/s_abc12345/stop", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("код %d, ожидался 204", rec.Code)
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Fatalf("каталог сессии не удалён: %v", err)
	}
	// Родительский каталог кэша на месте.
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("каталог кэша удалён: %v", err)
	}
}

// TestValidSessionID — идентификаторы выдаёт сервер (store.NewID("s") → «s_» + hex),
// поэтому allowlist не должен отбрасывать нормальные значения и должен отбрасывать
// всё, что похоже на путь.
func TestValidSessionID(t *testing.T) {
	good := []string{"s_0a1b2c3d", "s_ffffffff", "abc-123_x"}
	for _, id := range good {
		if !validSessionID(id) {
			t.Fatalf("validSessionID(%q) = false, ожидалось true", id)
		}
	}
	bad := []string{
		"", "..", "../..", "a/b", `a\b`, "s 123", "s/../x",
		"s_abc/../../etc", ".", "s_abc\x00def",
	}
	for _, id := range bad {
		if validSessionID(id) {
			t.Fatalf("validSessionID(%q) = true, ожидалось false", id)
		}
	}
	// Слишком длинный идентификатор — тоже отказ.
	if validSessionID(strings.Repeat("a", 65)) {
		t.Fatal("слишком длинный идентификатор не отброшен")
	}
}
