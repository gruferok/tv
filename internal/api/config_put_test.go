package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/fsmedia"
)

func putConfig(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	return rec
}

func newConfigServer(t *testing.T, cfg *config.Config) *Server {
	t.Helper()
	return New(&Deps{Cfg: cfg, Files: fsmedia.New(cfg.Files, nil, nil), TV: config.DefaultTVProfile(cfg)})
}

// PUT только с linkBudgetPercent не должен обнулять таймаут и размер кэша
// сегментов (ревью 2026-10-29, C11).
func TestConfigPutPlaybackPartialMerge(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := newConfigServer(t, cfg)
	rec := putConfig(t, srv, `{"playback":{"linkBudgetPercent":60}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: код %d (тело: %s)", rec.Code, rec.Body.String())
	}
	if cfg.Playback.LinkBudgetPercent != 60 {
		t.Fatalf("linkBudgetPercent = %d", cfg.Playback.LinkBudgetPercent)
	}
	if cfg.Playback.PlayTimeoutSec != 20 || cfg.Playback.HLSCacheSegments != 12 || cfg.Playback.SegmentSec != 4 {
		t.Fatalf("частичный PUT обнулил playback: %+v", cfg.Playback)
	}
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatalf("конфиг не записан: %v", err)
	}
	var onDisk struct {
		Playback config.Playback `json:"playback"`
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("конфиг на диске не читается: %v", err)
	}
	if onDisk.Playback.PlayTimeoutSec != 20 || onDisk.Playback.HLSCacheSegments != 12 {
		t.Fatalf("на диске потеряны поля playback: %+v", onDisk.Playback)
	}
}

// Ошибка записи конфига — 500, и runtime (roots) остаётся прежним: раньше новые
// корни уже были применены к файловому серверу (ревью 2026-10-29, C11).
func TestConfigPutSaveErrorKeepsRuntime(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, "Movies")
	newRoot := filepath.Join(base, "Films")
	for _, d := range []string{oldRoot, newRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	movie := filepath.Join(oldRoot, "Дюна.2021.mkv")
	if err := os.WriteFile(movie, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Files.Roots = []string{oldRoot}
	readOnly := filepath.Join(base, "ro")
	if err := os.MkdirAll(readOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Path = filepath.Join(readOnly, "orc.config.json") // запись невозможна
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(readOnly, 0o700) }()

	srv := newConfigServer(t, cfg)
	body, _ := json.Marshal(map[string]any{"files": map[string]any{"roots": []string{newRoot}}})
	rec := putConfig(t, srv, string(body))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("ошибка записи: код %d, ожидался 500 (тело: %s)", rec.Code, rec.Body.String())
	}
	if len(cfg.Files.Roots) != 1 || cfg.Files.Roots[0] != oldRoot {
		t.Fatalf("runtime-корни изменены, хотя запись не удалась: %v", cfg.Files.Roots)
	}
	if !srv.d.Files.Allowed(movie) {
		t.Fatal("файловый сервер перестал видеть старый корень после неудачной записи")
	}
}

// Проверка конфига до записи: недопустимый порт — 400 и без изменений.
func TestConfigPutValidatesBeforeSave(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := newConfigServer(t, cfg)
	rec := putConfig(t, srv, `{"playback":{"linkBudgetPercent":0}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("linkBudgetPercent=0: код %d, ожидался 400 (тело: %s)", rec.Code, rec.Body.String())
	}
	if cfg.Playback.LinkBudgetPercent != 70 {
		t.Fatalf("после 400 в памяти осталось %d", cfg.Playback.LinkBudgetPercent)
	}
}
