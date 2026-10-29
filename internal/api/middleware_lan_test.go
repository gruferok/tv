package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

func TestHealthSkipsTokenButHonorsLANRestriction(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Token = "test-token"
	cfg.Auth.AllowLanOnly = true
	s := &Server{d: &Deps{Cfg: cfg}}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := s.authMW(next)

	private := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	private.RemoteAddr = "192.168.1.25:1234"
	privateRec := httptest.NewRecorder()
	h.ServeHTTP(privateRec, private)
	if privateRec.Code != http.StatusNoContent {
		t.Fatalf("LAN health status = %d, want %d", privateRec.Code, http.StatusNoContent)
	}

	public := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	public.RemoteAddr = "203.0.113.25:1234"
	publicRec := httptest.NewRecorder()
	h.ServeHTTP(publicRec, public)
	if publicRec.Code != http.StatusUnauthorized {
		t.Fatalf("external health status = %d, want %d", publicRec.Code, http.StatusUnauthorized)
	}
}
