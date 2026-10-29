package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

func TestTokenRotationRollsBackOnSaveFailure(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Token = "old-token"
	cfg.Path = t.TempDir() // existing directory makes the atomic rename fail
	s := New(&Deps{Cfg: cfg})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	s.handleRotateToken(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := cfg.AuthSnapshot().Token; got != "old-token" {
		t.Fatalf("token after failed rotation = %q, want old token", got)
	}
}
