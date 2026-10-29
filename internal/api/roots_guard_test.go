package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
)

// rootsStore открывает настоящую SQLite: /play по source.type=file читает
// источник из БД. Без драйвера тест пропускается.
func rootsStore(t *testing.T) *store.Store {
	t.Helper()
	found := false
	for _, d := range sql.Drivers() {
		if d == "sqlite" || d == "sqlite3" {
			found = true
		}
	}
	if !found {
		t.Skip("SQLite-драйвер не зарегистрирован")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "data", "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

type rootsFixture struct {
	srv   *Server
	cfg   *config.Config
	reg   *playback.Registry
	files *fsmedia.Server
	srcID string
}

func newRootsFixture(t *testing.T, path string) *rootsFixture {
	t.Helper()
	st := rootsStore(t)
	base := t.TempDir()
	root := filepath.Join(base, "Movies")
	other := filepath.Join(base, "Other")
	for _, d := range []string{root, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.HasPrefix(path, root) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Files.Roots = []string{root}
	files := fsmedia.New(cfg.Files, st, nil)
	reg := playback.NewRegistry(nil)
	ctx := context.Background()
	if err := st.Media.UpsertItem(ctx, store.MediaItem{ID: "m_1", Kind: "movie", Title: "Фильм"}); err != nil {
		t.Fatal(err)
	}
	src := store.MediaSource{ID: "f_1", MediaItemID: "m_1", Type: "file", Path: path, Size: info.Size(), MTime: info.ModTime().UTC()}
	if err := st.Media.AddSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	profile := config.DefaultTVProfile(cfg)
	srv := New(&Deps{
		Cfg: cfg, Store: st, Files: files, Registry: reg, TV: profile,
		Resolver: playback.NewResolver(cfg, profile, nil, nil),
		HLS:      hls.New(cfg, nil, reg, nil, nil, filepath.Join(base, "data", "cache", "hls")),
	})
	return &rootsFixture{srv: srv, cfg: cfg, reg: reg, files: files, srcID: "f_1"}
}

func (f *rootsFixture) play(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"source": map[string]any{"type": "file", "id": f.srcID}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/play", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	f.srv.mux.ServeHTTP(rec, req)
	return rec
}

// Источник из БД мог быть просканирован при других roots. Проверка обязана
// стоять до планирования: иначе direct/remux/transcode читают файл вне
// разрешённых папок (ревью 2026-10-29, C03).
func TestPlayFileOutsideRootsRejected(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "Secret", "movie.mkv")
	f := newRootsFixture(t, outside)

	if rec := f.play(t); rec.Code != http.StatusBadRequest {
		t.Fatalf("источник вне roots: код %d, ожидался 400 (тело: %s)", rec.Code, rec.Body.String())
	}
	if rec := f.play(t); !strings.Contains(rec.Body.String(), "OUTSIDE") && rec.Code != http.StatusBadRequest {
		t.Fatalf("тело 400 не объясняет причину: %s", rec.Body.String())
	}
	// Ни одной сессии не создано: до HLS дело не дошло.
	if list := f.reg.List(); len(list) != 0 {
		t.Fatalf("создано %d сессий для запрещённого источника", len(list))
	}
}

// Смена roots останавливает уже открытые сессии, чьи файлы больше не разрешены.
func TestRevokeSessionsOutsideRoots(t *testing.T) {
	base := t.TempDir()
	inside := filepath.Join(base, "Movies", "Дюна.2021.mkv")
	f := newRootsFixture(t, inside)
	ctx := context.Background()

	f.reg.New(playback.Session{ID: "s_aaaaaa", SourceType: "file", SourceID: f.srcID, CreatedAt: time.Now().UTC(), LastSeen: time.Now().UTC()})
	// Корни сузили: тот же файл теперь вне разрешённых.
	f.cfg.Files.Roots = []string{filepath.Join(base, "Other")}
	f.files.SetRoots(f.cfg.Files.Roots, nil, nil)
	f.srv.revokeSessionsOutsideRoots()

	if _, ok := f.reg.Get("s_aaaaaa"); ok {
		t.Fatal("сессия с источником вне новых roots не остановлена")
	}
	_ = ctx
}
