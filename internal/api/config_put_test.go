package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
)

// PUT с одним полем playback не должен обнулять остальные поля (ревью 8, R9-02).
func TestConfigPutPartialPlaybackKeepsOtherFields(t *testing.T) {
	cfg := config.Default()
	cfg.Path = filepath.Join(t.TempDir(), "orc.config.json")
	cfg.Playback.PlayTimeoutSec = 77
	cfg.Playback.LinkBudgetPercent = 70
	s := &Server{d: &Deps{Cfg: cfg}}

	r := httptest.NewRequest(http.MethodPut, "/api/v1/config",
		strings.NewReader(`{"playback":{"linkBudgetPercent":50}}`))
	w := httptest.NewRecorder()
	s.handleConfigPut(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("статус %d: %s", w.Code, w.Body.String())
	}
	if cfg.Playback.LinkBudgetPercent != 50 {
		t.Errorf("linkBudgetPercent = %d, want 50", cfg.Playback.LinkBudgetPercent)
	}
	if cfg.Playback.PlayTimeoutSec != 77 {
		t.Errorf("playTimeoutSec стёрт: %d, want 77", cfg.Playback.PlayTimeoutSec)
	}
}
