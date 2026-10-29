package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
	"orc/internal/playback"
)

func TestHLSRouteMatchesNestedGSTURI(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = false
	s := New(&Deps{Cfg: cfg, Registry: playback.NewRegistry(nil)})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hls/session/seg/000001.m4s", nil)
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	// A matched route returns the handler's JSON 501 because this test omits HLS;
	// an unmatched ServeMux path would return its plain-text 404.
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("nested HLS request status = %d, want %d; body=%s", rec.Code, http.StatusNotImplemented, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got == "" || got == "text/plain; charset=utf-8" {
		t.Fatalf("nested URI did not reach the API handler: Content-Type=%q", got)
	}
}
