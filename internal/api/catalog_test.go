package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/catalog"
	"orc/internal/config"
	"orc/internal/store"
	"orc/internal/torrent"
)

type catalogTestDoer func(*http.Request) (*http.Response, error)

func (f catalogTestDoer) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestCatalogWhitelistDetailArtAndSearch(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "orc.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()

	// Локальный фильм с файлом и сохранённой позицией просмотра.
	if err := st.Media.UpsertItem(ctx, store.MediaItem{
		ID:          "m_dune1",
		Kind:        "movie",
		Title:       "Дюна",
		OrigTitle:   "Dune",
		Year:        2021,
		Overview:    "Пол Атрейдес на Арракисе.",
		DurationSec: 9300,
		Rating:      8.0,
	}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID:          "f_dune1",
		MediaItemID: "m_dune1",
		Type:        "file",
		Path:        `D:\Movies\Dune.2021.2160p.mkv`,
		Size:        25000000000,
		VCodec:      "hevc",
		ACodec:      "eac3",
		BitrateKbps: 24000,
		MTime:       now,
	}); err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if err := st.Playback.Start(ctx, store.Playback{
		ID:            "p_dune1",
		MediaItemID:   "m_dune1",
		MediaSourceID: "f_dune1",
		Session:       "s_dune1",
		Mode:          "direct",
		StartedAt:     now,
		PositionSec:   1800,
		DurationSec:   9300,
	}); err != nil {
		t.Fatalf("Playback.Start: %v", err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Token = "tok"
	cfg.Auth.AllowLanOnly = false
	cfg.Catalog.Provider = "tmdb"
	cfg.Catalog.BaseURL = "https://catalog-mock.local/v3"
	cfg.Catalog.TMDBKey = "test-key"
	cfg.Catalog.CacheDir = "data/posters"

	doer := catalogTestDoer(func(req *http.Request) (*http.Response, error) {
		u := req.URL.String()
		h := make(http.Header)
		switch {
		case strings.Contains(u, "/discover/movie"):
			h.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: 200,
				Header:     h,
				Body: io.NopCloser(bytes.NewBufferString(`{
					"results": [{
						"id": 693134,
						"title": "Дюна: Часть вторая",
						"original_title": "Dune: Part Two",
						"release_date": "2024-02-27",
						"overview": "Продолжение истории Арракиса.",
						"poster_path": "/dune2.jpg",
						"vote_average": 8.4
					}]
				}`)),
			}, nil
		case strings.Contains(u, "/search/"):
			h.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: 200,
				Header:     h,
				Body: io.NopCloser(bytes.NewBufferString(`{
					"results": [
						{
							"id": 438631,
							"media_type": "movie",
							"title": "Дюна",
							"release_date": "2021-09-15",
							"poster_path": "/dune1.jpg",
							"vote_average": 8.0
						},
						{
							"id": 900101,
							"media_type": "tv",
							"name": "Дюна: Пророчество",
							"first_air_date": "2024-11-17",
							"poster_path": "/dune_prophecy.jpg",
							"vote_average": 7.7
						}
					]
				}`)),
			}, nil
		case strings.Contains(u, "/images/"):
			h.Set("Content-Type", "image/jpeg")
			return &http.Response{
				StatusCode: 200,
				Header:     h,
				Body:       io.NopCloser(bytes.NewBufferString("\xff\xd8\xff\xe0art-bytes")),
			}, nil
		default:
			return &http.Response{StatusCode: 404, Header: h, Body: io.NopCloser(bytes.NewBufferString(`{}`))}, nil
		}
	})

	torr := &homeTorrentStub{
		items: []torrent.Info{
			{
				Hash:  "9f8a1122",
				Title: "Dune.2021.2160p.WEB-DL",
				Seeds: 42,
				Files: []torrent.FileInfo{{ID: 2, Path: "Dune.2021.2160p.mkv", Size: 19327352832}},
			},
		},
	}

	catSvc := catalog.NewService(cfg, st, torr, nil, doer)
	srv := New(&Deps{Cfg: cfg, Store: st, Torrent: torr, Catalog: catSvc})

	// 1. Раздел вне белого списка → 400 BAD_REQUEST.
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/books", nil)
	badReq.Header.Set("Authorization", "Bearer tok")
	badRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("неизвестный раздел должен давать 400, получено %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Категория movie совмещает локальную карточку и внешний провайдер, кэшируя постер.
	catReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/movie?page=1", nil)
	catReq.Header.Set("Authorization", "Bearer tok")
	catRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(catRec, catReq)
	if catRec.Code != http.StatusOK {
		t.Fatalf("GET /catalog/movie status = %d: %s", catRec.Code, catRec.Body.String())
	}
	var catRes catalog.CategoryResult
	if err := json.Unmarshal(catRec.Body.Bytes(), &catRes); err != nil {
		t.Fatalf("разбор ответа каталога: %v", err)
	}
	if len(catRes.Items) != 2 {
		t.Fatalf("ожидалось 2 карточки (локальная + TMDB), получено %d: %+v", len(catRes.Items), catRes.Items)
	}
	var cachedPoster string
	for _, it := range catRes.Items {
		if it.Poster != "" {
			cachedPoster = it.Poster
		}
	}
	if cachedPoster == "" {
		t.Fatalf("у карточки TMDB не закэширован постер: %+v", catRes.Items)
	}

	// Постер раздаётся через GET /api/v1/art/{name}.
	artReq := httptest.NewRequest(http.MethodGet, "/api/v1/art/"+cachedPoster, nil)
	artReq.Header.Set("Authorization", "Bearer tok")
	artRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(artRec, artReq)
	if artRec.Code != http.StatusOK || !strings.HasPrefix(artRec.Body.String(), "\xff\xd8\xff\xe0") {
		t.Fatalf("GET /art/%s вернул %d (%q)", cachedPoster, artRec.Code, artRec.Body.String())
	}

	// 3. Детали карточки m_dune1 объединяют локальный файл, раздачу TorrServer и прогресс просмотра.
	cardReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/m_dune1", nil)
	cardReq.Header.Set("Authorization", "Bearer tok")
	cardRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(cardRec, cardReq)
	if cardRec.Code != http.StatusOK {
		t.Fatalf("GET /catalog/m_dune1 status = %d: %s", cardRec.Code, cardRec.Body.String())
	}
	var detail catalog.CardDetail
	if err := json.Unmarshal(cardRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("разбор карточки: %v", err)
	}
	if len(detail.Sources) != 2 || detail.PositionSec != 1800 {
		t.Fatalf("ожидались 2 источника (файл + торрент) и позиция 1800 с, получено: %+v", detail)
	}

	// 4. Поиск совмещает карточки каталога, раздачи и локальные файлы с кириллицей.
	srchReq := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=dune&scope=all&page=1", nil)
	srchReq.Header.Set("Authorization", "Bearer tok")
	srchRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(srchRec, srchReq)
	if srchRec.Code != http.StatusOK {
		t.Fatalf("GET /search status = %d: %s", srchRec.Code, srchRec.Body.String())
	}
	var srchRes catalog.SearchResult
	if err := json.Unmarshal(srchRec.Body.Bytes(), &srchRes); err != nil {
		t.Fatalf("разбор поиска: %v", err)
	}
	if len(srchRes.TMDB) < 2 || len(srchRes.Torrents) != 1 || len(srchRes.Files) != 1 {
		t.Fatalf("поиск не объединил все три контура: %+v", srchRes)
	}
}
