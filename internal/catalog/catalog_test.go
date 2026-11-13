package catalog

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"orc/internal/config"
	"orc/internal/store"
)

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func httpResp(status int, ct, body string) *http.Response {
	h := make(http.Header)
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func TestParseFilenameMoviesAndSeries(t *testing.T) {
	cases := []struct {
		in         string
		wantTitle  string
		wantYear   int
		wantRes    string
		wantSeason int
		wantEp     int
		wantKind   string
	}{
		{
			in:        `D:\Movies\Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265.mkv`,
			wantTitle: "Dune Part Two",
			wantYear:  2024,
			wantRes:   "2160p",
			wantKind:  "movie",
		},
		{
			in:        `Дюна (2021) BDRip 1080p.mkv`,
			wantTitle: "Дюна",
			wantYear:  2021,
			wantRes:   "1080p",
			wantKind:  "movie",
		},
		{
			in:         `D:\Series\Severance.S01E03.1080p.WEBRip.x265.mkv`,
			wantTitle:  "Severance",
			wantRes:    "1080p",
			wantSeason: 1,
			wantEp:     3,
			wantKind:   "tv",
		},
		{
			in:         `Во все тяжкие 2x05 720p.mp4`,
			wantTitle:  "Во все тяжкие",
			wantRes:    "720p",
			wantSeason: 2,
			wantEp:     5,
			wantKind:   "tv",
		},
		{
			in:        `The.Matrix.1999.4K.UHD.Remux.mkv`,
			wantTitle: "The Matrix",
			wantYear:  1999,
			wantRes:   "2160p",
			wantKind:  "movie",
		},
	}

	for _, tc := range cases {
		got := ParseFilename(tc.in)
		if got.Title != tc.wantTitle || got.Year != tc.wantYear || got.Resolution != tc.wantRes ||
			got.Season != tc.wantSeason || got.Episode != tc.wantEp || got.Kind != tc.wantKind {
			t.Fatalf("ParseFilename(%q) = %+v, ожидалось title=%q year=%d res=%q S%02dE%02d kind=%q",
				tc.in, got, tc.wantTitle, tc.wantYear, tc.wantRes, tc.wantSeason, tc.wantEp, tc.wantKind)
		}
	}
}

func TestPosterCacheDownloadsOnceAndReusesDisk(t *testing.T) {
	dir := t.TempDir()
	cache := NewPosterCache(dir)
	var downloads int32

	fetcher := func(_ context.Context, ref string) ([]byte, string, error) {
		atomic.AddInt32(&downloads, 1)
		return []byte("\xff\xd8\xff\xe0fake-jpeg-" + ref), "image/jpeg", nil
	}

	name1, err := cache.Ensure(context.Background(), "/poster_dune.jpg", fetcher)
	if err != nil {
		t.Fatalf("Ensure 1: %v", err)
	}
	if !strings.HasPrefix(name1, "p_") || !strings.HasSuffix(name1, ".jpg") {
		t.Fatalf("неожиданное имя постера: %q", name1)
	}
	if _, err := os.Stat(filepath.Join(dir, name1)); err != nil {
		t.Fatalf("файл постера не создан на диске: %v", err)
	}

	name2, err := cache.Ensure(context.Background(), "/poster_dune.jpg", fetcher)
	if err != nil {
		t.Fatalf("Ensure 2: %v", err)
	}
	if name2 != name1 {
		t.Fatalf("повторный вызов вернул другое имя: %q != %q", name2, name1)
	}
	if got := atomic.LoadInt32(&downloads); got != 1 {
		t.Fatalf("ожидалась ровно 1 загрузка из сети, получено %d", got)
	}
}

func TestMatchFileAndDegradationWhenProviderFails(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "orc.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Catalog.Provider = "tmdb"
	cfg.Catalog.BaseURL = "https://catalog-mock.local/v3"
	cfg.Catalog.TMDBKey = "test-key"
	cfg.Catalog.CacheDir = "data/posters"

	// 1. Успешный ответ провайдера + кэширование постера.
	okDoer := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		u := req.URL.String()
		switch {
		case strings.Contains(u, "/search/movie"):
			return httpResp(200, "application/json", `{
				"results": [{
					"id": 438631,
					"title": "Дюна",
					"original_title": "Dune",
					"release_date": "2021-09-15",
					"overview": "Наследник дома Атрейдесов отправляется на Арракис.",
					"poster_path": "/dune2021.jpg",
					"vote_average": 8.1
				}]
			}`), nil
		case strings.Contains(u, "/images/"):
			return httpResp(200, "image/jpeg", "\xff\xd8\xff\xe0poster-bytes"), nil
		default:
			return httpResp(404, "application/json", `{}`), nil
		}
	})

	svc := NewService(cfg, st, nil, nil, okDoer)
	card, parsed := svc.MatchFile(context.Background(), `D:\Movies\Dune.2021.2160p.WEB-DL.mkv`)
	if parsed.Year != 2021 || parsed.Resolution != "2160p" {
		t.Fatalf("неожиданный разбор имени: %+v", parsed)
	}
	if card.Title != "Дюна" || card.Poster == "" || card.Rating != 8.1 {
		t.Fatalf("карточка не обогатилась от провайдера: %+v", card)
	}
	posterOnDisk := filepath.Join(dir, "data", "posters", card.Poster)
	if _, err := os.Stat(posterOnDisk); err != nil {
		t.Fatalf("постер не сохранён в catalog.cacheDir: %v", err)
	}

	// 2. Провайдер упал по сети: ListCategory и MatchFile не падают, а отдают локальные данные.
	brokenDoer := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("сеть недоступна")
	})
	svcDown := NewService(cfg, st, nil, nil, brokenDoer)

	fallbackCard, _ := svcDown.MatchFile(context.Background(), `D:\Movies\Blade.Runner.2049.2017.1080p.mkv`)
	if fallbackCard.Title != "Blade Runner 2049" || fallbackCard.Year != 2017 {
		t.Fatalf("деградация MatchFile сломана: %+v", fallbackCard)
	}

	catRes, err := svcDown.ListCategory(context.Background(), "movie", "", 1, 20)
	if err != nil {
		t.Fatalf("ListCategory при падении провайдера вернул ошибку: %v", err)
	}
	if !catRes.Degraded || len(catRes.Items) < 2 {
		t.Fatalf("ожидалась мягкая деградация с локальными карточками, получено: %+v", catRes)
	}
}
