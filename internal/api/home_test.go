package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/store"
	"orc/internal/torrent"
)

type homeTorrentStub struct {
	torrent.Engine
	items []torrent.Info
}

func (e *homeTorrentStub) Health(context.Context) error { return nil }

func (e *homeTorrentStub) List(context.Context) ([]torrent.Info, error) {
	return e.items, nil
}

func TestHomeEmptySectionsDoNotBreakAndRespectLimit(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true

	srv := New(&Deps{Cfg: cfg, Store: st})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/home?limit=7", nil)
	req.RemoteAddr = "192.168.1.60:51000"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/home: код %d (%s)", rec.Code, rec.Body.String())
	}
	var resp HomeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal HomeResponse: %v", err)
	}
	if resp.Limit != 7 {
		t.Fatalf("ожидался limit=7, получено %d", resp.Limit)
	}
	if len(resp.Sections) != 4 {
		t.Fatalf("ожидались 4 канонические секции, получено %d", len(resp.Sections))
	}
	wantIDs := []string{"continue", "torrents", "files", "online"}
	for i, wid := range wantIDs {
		if resp.Sections[i].ID != wid {
			t.Fatalf("секция #%d: ожидался id %q, получено %q", i, wid, resp.Sections[i].ID)
		}
		if resp.Sections[i].Items == nil || len(resp.Sections[i].Items) != 0 {
			t.Fatalf("секция %q должна быть пустым срезом [], получено: %#v", wid, resp.Sections[i].Items)
		}
	}
}

func TestHomeUnifiedItemsAcrossAllFourSections(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
	if err := st.Media.UpsertItem(ctx, store.MediaItem{
		ID:          "m_dune",
		Kind:        "movie",
		Title:       "Дюна",
		Year:        2021,
		PosterLocal: "dune.jpg",
		DurationSec: 9000,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID:          "f_dune",
		MediaItemID: "m_dune",
		Type:        "file",
		Path:        "D:/Movies/Dune.2021.mkv",
		Size:        12_000_000_000,
		MTime:       now,
	}); err != nil {
		t.Fatalf("AddSource file: %v", err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID:          "u_live",
		MediaItemID: "m_dune",
		Type:        "online",
		Path:        "https://cinema.example.test/watch/1",
		MTime:       now,
	}); err != nil {
		t.Fatalf("AddSource online: %v", err)
	}
	if err := st.Playback.Start(ctx, store.Playback{
		ID:            "pb_1",
		MediaItemID:   "m_dune",
		MediaSourceID: "f_dune",
		Session:       "s_1",
		Mode:          "direct",
		StartedAt:     now,
		PositionSec:   1800,
		DurationSec:   9000,
	}); err != nil {
		t.Fatalf("Playback.Start: %v", err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true

	torr := &homeTorrentStub{
		items: []torrent.Info{
			{
				Hash:     "9f8a7b6c5d4e",
				Title:    "Dune.Part.Two.2160p",
				Progress: 0.42,
				Files:    []torrent.FileInfo{{ID: 1, Path: "Dune2.mkv", Size: 25_000_000_000}},
			},
			{
				Hash:     "112233445566",
				Title:    "Extra.Movie.1080p",
				Progress: 0.10,
			},
		},
	}

	srv := New(&Deps{Cfg: cfg, Store: st, Torrent: torr})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/home?limit=1", nil)
	req.RemoteAddr = "192.168.1.60:51000"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/home: код %d (%s)", rec.Code, rec.Body.String())
	}
	var resp HomeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal HomeResponse: %v", err)
	}
	if len(resp.Continue) != 1 || resp.Continue[0].Poster != "dune.jpg" || resp.Continue[0].Source == nil || resp.Continue[0].Source.Type != "file" {
		t.Fatalf("секция continue некорректна: %+v", resp.Continue)
	}
	if len(resp.Torrents) != 1 || resp.Torrents[0].Source == nil || resp.Torrents[0].Source.Type != "torrent" || !resp.Torrents[0].Playable {
		t.Fatalf("секция torrents (с limit=1) некорректна: %+v", resp.Torrents)
	}
	if len(resp.Files) != 1 || resp.Files[0].Source == nil || resp.Files[0].Source.ID != "f_dune" {
		t.Fatalf("секция files некорректна: %+v", resp.Files)
	}
	if len(resp.Online) != 1 || resp.Online[0].Source == nil || resp.Online[0].Source.Type != "online" {
		t.Fatalf("секция online некорректна: %+v", resp.Online)
	}
}
