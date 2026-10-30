package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"orc/internal/config"
	"orc/internal/hls"
	"orc/internal/playback"
)

func TestPlayStopUnknownSessionCannotDeleteOutsideHLSCache(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	parent := filepath.Dir(cacheDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(parent, "keep.db")
	if err := os.WriteFile(sentinel, []byte("important"), 0o600); err != nil {
		t.Fatal(err)
	}

	registry := playback.NewRegistry(nil)
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	server := New(&Deps{
		Cfg: cfg, Registry: registry,
		HLS: hls.New(cfg, nil, registry, nil, nil, cacheDir),
	})
	// The Go 1.22 ServeMux currently redirects these escaped dot/slash paths
	// before routing. Keep a route-level regression: neither request may succeed
	// as a stop or touch files outside the cache.
	for _, path := range []string{
		"/api/v1/play/%2e%2e/stop",
		"/api/v1/play/..%2F..%2Fdata/stop",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		rec := httptest.NewRecorder()
		server.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMovedPermanently && rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Errorf("traversal stop %q returned unexpected status=%d; body=%s", path, rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Fatalf("stop %q removed data outside HLS cache: %v", path, err)
		}
	}

	// Defense in depth: if a router ever passes a decoded traversal PathValue,
	// the endpoint itself rejects it with 400 before touching the HLS proxy.
	badReq := httptest.NewRequest(http.MethodPost, "/", nil)
	badReq.SetPathValue("session", "../../data")
	badRec := httptest.NewRecorder()
	server.handlePlayStop(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("direct traversal PathValue status=%d, want 400", badRec.Code)
	}

	// A syntactically valid but unknown session is a 404 and cannot trigger Stop.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/play/s_unknown/stop", nil)
	rec := httptest.NewRecorder()
	server.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown valid session status=%d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}
