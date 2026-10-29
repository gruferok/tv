package api

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/fsmedia"
)

func TestConfigPutMergesPartialPlaybackPatch(t *testing.T) {
	cfg := config.Default()
	cfg.Path = filepath.Join(t.TempDir(), "orc.config.json")
	s := New(&Deps{Cfg: cfg})
	r := httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(`{"playback":{"linkBudgetPercent":60}}`))
	w := httptest.NewRecorder()
	s.handleConfigPut(w, r)
	if w.Code != 200 {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	if cfg.Playback.LinkBudgetPercent != 60 || cfg.Playback.PlayTimeoutSec != 20 || cfg.Playback.HLSCacheSegments != 12 || cfg.Playback.SegmentSec != 4 {
		t.Fatalf("partial playback patch damaged values: %+v", cfg.Playback)
	}
	if _, err := os.Stat(cfg.Path); err != nil {
		t.Fatalf("config wasn't persisted: %v", err)
	}
}

func TestConfigPutSaveFailureDoesNotApplyRoots(t *testing.T) {
	cfg := config.Default()
	oldRoot := filepath.Join(t.TempDir(), "old")
	cfg.Files.Roots = []string{oldRoot}
	blockedPath := filepath.Join(t.TempDir(), "config-target")
	if err := os.Mkdir(blockedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Path = blockedPath // rename temp file over an existing directory must fail
	files := fsmedia.New(cfg.Files, nil, nil)
	s := New(&Deps{Cfg: cfg, Files: files})
	r := httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(`{"files":{"roots":["/new-root"]}}`))
	w := httptest.NewRecorder()
	s.handleConfigPut(w, r)
	if w.Code != 500 {
		t.Fatalf("status = %d, want 500: %s", w.Code, w.Body.String())
	}
	if len(cfg.Files.Roots) != 1 || cfg.Files.Roots[0] != oldRoot {
		t.Fatalf("live config roots changed after failed save: %v", cfg.Files.Roots)
	}
	got := files.Roots()
	if len(got) != 1 || got[0] != oldRoot {
		t.Fatalf("file server roots changed after failed save: %v", got)
	}
}
