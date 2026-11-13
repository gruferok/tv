package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	snap := cfg.Snapshot()
	if snap.Playback.LinkBudgetPercent != 60 {
		t.Fatalf("linkBudgetPercent = %d", snap.Playback.LinkBudgetPercent)
	}
	if snap.Playback.PlayTimeoutSec != 20 || snap.Playback.HLSCacheSegments != 12 || snap.Playback.SegmentSec != 4 {
		t.Fatalf("частичный PUT обнулил playback: %+v", snap.Playback)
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
	snap := cfg.Snapshot()
	if len(snap.Files.Roots) != 1 || snap.Files.Roots[0] != oldRoot {
		t.Fatalf("runtime-корни изменены, хотя запись не удалась: %v", snap.Files.Roots)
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
	if got := cfg.Snapshot().Playback.LinkBudgetPercent; got != 70 {
		t.Fatalf("после 400 в памяти осталось %d", got)
	}
}

// Конкурентные PUT /api/v1/config, SaveTVToken и чтения через полную цепочку
// мидлварей не должны давать гонку данных на Config и TVProfile (C11, -race).
func TestConfigPutConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	rootA := filepath.Join(dir, "MoviesA")
	rootB := filepath.Join(dir, "MoviesB")
	for _, d := range []string{rootA, rootB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Files.Roots = []string{rootA}
	token, err := cfg.EnsureToken()
	if err != nil {
		t.Fatalf("EnsureToken: %v", err)
	}

	srv := newConfigServer(t, cfg)
	bodyABytes, _ := json.Marshal(map[string]any{
		"files":    map[string]any{"roots": []string{rootA}},
		"playback": map[string]any{"linkBudgetPercent": 60},
		"log":      map[string]any{"level": "debug"},
	})
	bodyBBytes, _ := json.Marshal(map[string]any{
		"files":    map[string]any{"roots": []string{rootB}},
		"playback": map[string]any{"linkBudgetPercent": 75},
		"log":      map[string]any{"level": "info"},
	})
	payloads := [2]string{string(bodyABytes), string(bodyBBytes)}

	doReq := func(method, path, body string) int {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.handler.ServeHTTP(rec, r)
		return rec.Code
	}

	var wg sync.WaitGroup
	// Писатель PUT /api/v1/config.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if code := doReq(http.MethodPut, "/api/v1/config", payloads[i%2]); code != http.StatusOK {
				t.Errorf("PUT /api/v1/config: код %d", code)
				return
			}
		}
	}()
	// Фоновый писатель токена паринга ТВ.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := cfg.SaveTVToken("tv-token"); err != nil {
				t.Errorf("SaveTVToken: %v", err)
				return
			}
		}
	}()
	// Параллельные читатели конфига, профиля ТВ, метрик, схемы и health через authMW.
	readPaths := []string{
		"/api/v1/config",
		"/api/v1/health",
		"/api/v1/tv-profile",
		"/api/v1/debug/metrics",
		"/api/v1/meta/schema",
	}
	for _, p := range readPaths {
		path := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if code := doReq(http.MethodGet, path, ""); code != http.StatusOK {
					t.Errorf("GET %s: код %d", path, code)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestConfigPutUpdatesDeliveryMode(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := newConfigServer(t, cfg)

	rec := putConfig(t, srv, `{"delivery":{"mode":"pc-proxy","proxyAddr":"127.0.0.1:2080"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT delivery=pc-proxy: код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
	snap := cfg.Snapshot()
	if snap.Delivery.Mode != "pc-proxy" || snap.Delivery.ProxyAddr != "127.0.0.1:2080" {
		t.Fatalf("delivery не применился: %+v", snap.Delivery)
	}

	recBad := putConfig(t, srv, `{"delivery":{"mode":"invalid-mode"}}`)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("PUT невалидного delivery.mode: код %d, ожидался 400 (тело: %s)", recBad.Code, recBad.Body.String())
	}
	if cfg.Snapshot().Delivery.Mode != "pc-proxy" {
		t.Fatal("после 400 сохранённый delivery.mode не должен измениться")
	}
}

