package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
)

// TestPlayFileOutsideRootsIsRejected — файл, чей путь вне files.roots, не должен
// попадать в HLS: путь из БД уходил в ffmpeg без проверки корней, тогда как
// прямая раздача тот же путь отсекает (fsmedia.ErrOutsideRoots).
//
// Регрессия (ревью 6 §2 / 10 §10-01, rev/2.md X-6).
func TestPlayFileOutsideRootsIsRejected(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "movies")
	outside := filepath.Join(root, "private")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("не создать %s: %v", d, err)
		}
	}
	// Файл вне разрешённого корня, но уже в каталоге (скан его увидел раньше).
	outsideFile := filepath.Join(outside, "secret.mkv")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("не создать файл: %v", err)
	}

	// Конфиг и БД.
	cfg := config.Default()
	cfg.Files.Roots = []string{allowed}
	cfg.Files.Extensions = []string{".mkv"}
	st, err := store.Open(filepath.Join(root, "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Строка в каталоге с путём вне корня (как после смены files.roots).
	ctx := context.Background()
	itemID := fsmedia.ItemIDFor(outsideFile)
	srcID := fsmedia.SourceIDFor(outsideFile)
	if err := st.Media.UpsertBatch(ctx,
		[]store.MediaItem{{ID: itemID, Kind: "movie", Title: "secret"}},
		[]store.MediaSource{{ID: srcID, MediaItemID: itemID, Type: "file", Path: outsideFile,
			Size: 1, Container: ".mkv"}}); err != nil {
		t.Fatalf("UpsertBatch: %v", err)
	}

	files := fsmedia.New(cfg.Files, st, nil)
	reg := playback.NewRegistry(nil)
	resolver := playback.NewResolver(cfg, config.DefaultTVProfile(cfg), nil, nil)
	srv := New(&Deps{Cfg: cfg, Store: st, Files: files, Registry: reg, Resolver: resolver,
		HLS: hls.New(cfg, nil, reg, nil, nil, filepath.Join(root, "cache", "hls"))})

	body := `{"source":{"type":"file","id":"` + srcID + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/play", strings.NewReader(body))
	req.RemoteAddr = "192.168.1.50:5555"
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код %d, ожидался 400 (файл вне разрешённых корней): %s", rec.Code, rec.Body.String())
	}
	if len(reg.List()) != 0 {
		t.Fatalf("сессия создана, хотя файл вне корней: %d", len(reg.List()))
	}
}
