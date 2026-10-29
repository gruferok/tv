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
)

// newConfigServer — сервер с валидным дефолтным конфигом и путём в temp.
func newConfigServer(t *testing.T) (*Server, *config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Files.Roots = []string{t.TempDir()}
	cfg.Path = filepath.Join(t.TempDir(), "orc.config.json")
	if err := cfg.SaveLocked(cfg.Path); err != nil {
		t.Fatalf("исходный конфиг: %v", err)
	}
	return New(&Deps{Cfg: cfg, TV: config.DefaultTVProfile(cfg)}), cfg
}

func putConfig(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// TestConfigPutMergesPlayback — PUT с одним полем не должен обнулять остальные.
// Раньше объект playback заменялся целиком: панель, приславшая только
// linkBudgetPercent, получала playTimeoutSec=0 и hlsCacheSegments=0, то есть
// HLS-прокси переставал ждать сегменты (находки 7, 10).
func TestConfigPutMergesPlayback(t *testing.T) {
	s, cfg := newConfigServer(t)
	before := cfg.Playback
	rec := putConfig(t, s, `{"playback":{"linkBudgetPercent":50}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, тело: %s", rec.Code, rec.Body.String())
	}
	if cfg.Playback.LinkBudgetPercent != 50 {
		t.Errorf("linkBudgetPercent = %d, ожидалось 50", cfg.Playback.LinkBudgetPercent)
	}
	if cfg.Playback.PlayTimeoutSec != before.PlayTimeoutSec {
		t.Errorf("playTimeoutSec = %d, ожидалось прежнее %d", cfg.Playback.PlayTimeoutSec, before.PlayTimeoutSec)
	}
	if cfg.Playback.HLSCacheSegments != before.HLSCacheSegments {
		t.Errorf("hlsCacheSegments = %d, ожидалось прежнее %d", cfg.Playback.HLSCacheSegments, before.HLSCacheSegments)
	}
	if cfg.Playback.SegmentSec != 4 {
		t.Errorf("segmentSec = %d, ожидалось 4", cfg.Playback.SegmentSec)
	}
	// Запись действительно ушла в файл: после перезапуска настройки те же.
	var onDisk config.Config
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatalf("файл конфига: %v", err)
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("разбор файла: %v", err)
	}
	if onDisk.Playback.LinkBudgetPercent != 50 || onDisk.Playback.PlayTimeoutSec != before.PlayTimeoutSec {
		t.Errorf("на диске playback = %+v", onDisk.Playback)
	}
}

// TestConfigPutMergesLog — пустые поля log означают «не менять», а не «стереть».
func TestConfigPutMergesLog(t *testing.T) {
	s, cfg := newConfigServer(t)
	cfg.Log.Level, cfg.Log.KeepDays = "warn", 30
	rec := putConfig(t, s, `{"log":{"connectionsLog":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, тело: %s", rec.Code, rec.Body.String())
	}
	if cfg.Log.Level != "warn" || cfg.Log.KeepDays != 30 {
		t.Errorf("log = %+v, ожидалось прежние level/keepDays", cfg.Log)
	}
	if !cfg.Log.ConnectionsLog {
		t.Error("connectionsLog не применился")
	}
}

// TestConfigPutRejectsInvalid — Validate вызывается ДО применения: кривое значение
// не должно оставить память изменённой (раньше files применялись до проверки).
func TestConfigPutRejectsInvalid(t *testing.T) {
	s, cfg := newConfigServer(t)
	before := cfg.Playback
	rec := putConfig(t, s, `{"playback":{"linkBudgetPercent":400}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код %d, тело: %s", rec.Code, rec.Body.String())
	}
	if cfg.Playback != before {
		t.Errorf("playback изменён при ошибке: %+v", cfg.Playback)
	}
	rec = putConfig(t, s, `{"files":{"roots":[]}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("пустые roots: код %d", rec.Code)
	}
	if len(cfg.Files.Roots) == 0 {
		t.Error("roots стёрты при ошибке валидации")
	}
}

// TestConfigPutRollsBackOnSaveError — если файл записать не удалось, память
// обязана вернуться к прежнему конфигу: иначе orc живёт с настройками, которых
// нет на диске, и после перезапуска «само откатилось».
func TestConfigPutRollsBackOnSaveError(t *testing.T) {
	s, cfg := newConfigServer(t)
	beforeFiles, beforePlayback := cfg.Files, cfg.Playback

	// .tmp-путь занят каталогом — запись временного файла не удастся.
	if err := os.MkdirAll(cfg.Path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	rec := putConfig(t, s, `{"files":{"roots":["`+strings.ReplaceAll(root, `\`, `\\`)+`"]},"playback":{"linkBudgetPercent":30}}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d, ожидалась 500; тело: %s", rec.Code, rec.Body.String())
	}
	if cfg.Playback != beforePlayback {
		t.Errorf("playback не откачен: %+v", cfg.Playback)
	}
	if len(cfg.Files.Roots) != len(beforeFiles.Roots) || cfg.Files.Roots[0] != beforeFiles.Roots[0] {
		t.Errorf("files не откачены: %+v", cfg.Files.Roots)
	}
	if got := s.d.TV.Video.MaxBitrateMbps; got != config.TVProfileBudget(s.d.TV.MaxLinkMbps, beforePlayback.LinkBudgetPercent) {
		t.Errorf("бюджет канала = %d, ожидался пересчёт от прежнего конфига", got)
	}
}
