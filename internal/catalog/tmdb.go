package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"orc/internal/config"
)

// HTTPDoer абстрагирует HTTP-клиент для unit-тестов без открытия сетевых сокетов.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// ProviderItem — карточка от внешнего провайдера метаданных (TMDB и совместимые).
type ProviderItem struct {
	ExternalID  int      `json:"externalId"`
	Kind        string   `json:"kind"` // movie | tv
	Title       string   `json:"title"`
	OrigTitle   string   `json:"origTitle,omitempty"`
	Year        int      `json:"year,omitempty"`
	Overview    string   `json:"overview,omitempty"`
	PosterRef   string   `json:"posterRef,omitempty"`
	BackdropRef string   `json:"backdropRef,omitempty"`
	Rating      float64  `json:"rating,omitempty"`
	RuntimeSec  int      `json:"runtimeSec,omitempty"`
	Genres      []string `json:"genres,omitempty"`
}

// Provider — интерфейс внешнего источника карточек и постеров.
type Provider interface {
	Name() string
	Enabled() bool
	Discover(ctx context.Context, kind, genre string, page int) ([]ProviderItem, error)
	Search(ctx context.Context, query, kind string, page int) ([]ProviderItem, error)
	Detail(ctx context.Context, kind string, externalID int) (ProviderItem, error)
	FetchPoster(ctx context.Context, posterRef string) ([]byte, string, error)
}

// ErrProviderDisabled возвращается, когда провайдер выключен или не задан API-ключ.
var ErrProviderDisabled = errors.New("провайдер каталога не настроен")

// TMDBProvider реализует Provider поверх REST API TMDB v3 (или совместимого зеркала из catalog.baseUrl).
type TMDBProvider struct {
	baseURL     string
	apiKey      string
	language    string
	posterWidth int
	http        HTTPDoer
}

// NewProvider создаёт провайдер по секции config.Catalog.
func NewProvider(cfg config.Catalog, doer HTTPDoer) Provider {
	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if prov == "" {
		prov = "tmdb"
	}
	if prov == "none" || prov == "off" || prov == "disabled" {
		return noopProvider{}
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "https://api.themoviedb.org/3"
	}
	lang := strings.TrimSpace(cfg.Language)
	if lang == "" {
		lang = "ru-RU"
	}
	pw := cfg.PosterWidth
	if pw <= 0 {
		pw = 780
	}
	if doer == nil {
		doer = &http.Client{Timeout: 6 * time.Second}
	}
	return &TMDBProvider{
		baseURL:     base,
		apiKey:      strings.TrimSpace(cfg.TMDBKey),
		language:    lang,
		posterWidth: pw,
		http:        doer,
	}
}

func (p *TMDBProvider) Name() string  { return "tmdb" }
func (p *TMDBProvider) Enabled() bool { return p != nil && p.apiKey != "" }

type tmdbListPayload struct {
	Results []tmdbRawItem `json:"results"`
}

type tmdbRawItem struct {
	ID             int     `json:"id"`
	MediaType      string  `json:"media_type"`
	Title          string  `json:"title"`
	Name           string  `json:"name"`
	OriginalTitle  string  `json:"original_title"`
	OriginalName   string  `json:"original_name"`
	ReleaseDate    string  `json:"release_date"`
	FirstAirDate   string  `json:"first_air_date"`
	Overview       string  `json:"overview"`
	PosterPath     string  `json:"poster_path"`
	BackdropPath   string  `json:"backdrop_path"`
	VoteAverage    float64 `json:"vote_average"`
	Runtime        int     `json:"runtime"`
	EpisodeRunTime []int   `json:"episode_run_time"`
	Genres         []struct {
		Name string `json:"name"`
	} `json:"genres"`
}

func (p *TMDBProvider) Discover(ctx context.Context, kind, genre string, page int) ([]ProviderItem, error) {
	if !p.Enabled() {
		return nil, ErrProviderDisabled
	}
	if kind != "movie" && kind != "tv" {
		return nil, fmt.Errorf("неподдерживаемый раздел каталога: %s", kind)
	}
	if page < 1 {
		page = 1
	}
	q := url.Values{}
	q.Set("api_key", p.apiKey)
	q.Set("language", p.language)
	q.Set("page", strconv.Itoa(page))
	if strings.TrimSpace(genre) != "" {
		q.Set("with_genres", strings.TrimSpace(genre))
	}
	var payload tmdbListPayload
	if err := p.getJSON(ctx, p.baseURL+"/discover/"+kind+"?"+q.Encode(), &payload); err != nil {
		return nil, err
	}
	out := make([]ProviderItem, 0, len(payload.Results))
	for _, r := range payload.Results {
		out = append(out, r.toItem(kind))
	}
	return out, nil
}

func (p *TMDBProvider) Search(ctx context.Context, query, kind string, page int) ([]ProviderItem, error) {
	if !p.Enabled() {
		return nil, ErrProviderDisabled
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if page < 1 {
		page = 1
	}
	endpoint := "multi"
	if kind == "movie" || kind == "tv" {
		endpoint = kind
	}
	q := url.Values{}
	q.Set("api_key", p.apiKey)
	q.Set("language", p.language)
	q.Set("query", query)
	q.Set("page", strconv.Itoa(page))
	var payload tmdbListPayload
	if err := p.getJSON(ctx, p.baseURL+"/search/"+endpoint+"?"+q.Encode(), &payload); err != nil {
		return nil, err
	}
	out := make([]ProviderItem, 0, len(payload.Results))
	for _, r := range payload.Results {
		itemKind := kind
		if itemKind == "" {
			if r.MediaType == "tv" || (r.Title == "" && r.Name != "") {
				itemKind = "tv"
			} else if r.MediaType == "person" {
				continue
			} else {
				itemKind = "movie"
			}
		}
		out = append(out, r.toItem(itemKind))
	}
	return out, nil
}

func (p *TMDBProvider) Detail(ctx context.Context, kind string, externalID int) (ProviderItem, error) {
	if !p.Enabled() {
		return ProviderItem{}, ErrProviderDisabled
	}
	if kind != "movie" && kind != "tv" {
		kind = "movie"
	}
	q := url.Values{}
	q.Set("api_key", p.apiKey)
	q.Set("language", p.language)
	var raw tmdbRawItem
	u := fmt.Sprintf("%s/%s/%d?%s", p.baseURL, kind, externalID, q.Encode())
	if err := p.getJSON(ctx, u, &raw); err != nil {
		return ProviderItem{}, err
	}
	return raw.toItem(kind), nil
}

func (p *TMDBProvider) FetchPoster(ctx context.Context, posterRef string) ([]byte, string, error) {
	if p == nil || p.http == nil {
		return nil, "", ErrProviderDisabled
	}
	u := p.posterURL(posterRef)
	if u == "" {
		return nil, "", errors.New("пустая ссылка на постер")
	}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, "", err
	}
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("загрузка постера вернула HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxPosterBytes+1))
	if err != nil {
		return nil, "", err
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func (p *TMDBProvider) posterURL(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ref
	}
	if !strings.HasPrefix(ref, "/") {
		ref = "/" + ref
	}
	w := "w780"
	switch {
	case p.posterWidth >= 1000:
		w = "w1280"
	case p.posterWidth >= 600:
		w = "w780"
	default:
		w = "w500"
	}
	if strings.Contains(p.baseURL, "themoviedb.org") {
		return "https://image.tmdb.org/t/p/" + w + ref
	}
	return p.baseURL + "/images/" + w + ref
}

func (p *TMDBProvider) getJSON(ctx context.Context, rawURL string, dst any) error {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return err
	}
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("провайдер каталога ответил HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(dst)
}

func (r tmdbRawItem) toItem(kind string) ProviderItem {
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = strings.TrimSpace(r.Name)
	}
	orig := strings.TrimSpace(r.OriginalTitle)
	if orig == "" {
		orig = strings.TrimSpace(r.OriginalName)
	}
	dateStr := r.ReleaseDate
	if dateStr == "" {
		dateStr = r.FirstAirDate
	}
	year := 0
	if len(dateStr) >= 4 {
		if y, err := strconv.Atoi(dateStr[:4]); err == nil {
			year = y
		}
	}
	runtimeSec := r.Runtime * 60
	if runtimeSec == 0 && len(r.EpisodeRunTime) > 0 {
		runtimeSec = r.EpisodeRunTime[0] * 60
	}
	var genres []string
	for _, g := range r.Genres {
		if g.Name != "" {
			genres = append(genres, g.Name)
		}
	}
	return ProviderItem{
		ExternalID:  r.ID,
		Kind:        kind,
		Title:       title,
		OrigTitle:   orig,
		Year:        year,
		Overview:    strings.TrimSpace(r.Overview),
		PosterRef:   strings.TrimSpace(r.PosterPath),
		BackdropRef: strings.TrimSpace(r.BackdropPath),
		Rating:      r.VoteAverage,
		RuntimeSec:  runtimeSec,
		Genres:      genres,
	}
}

type noopProvider struct{}

func (noopProvider) Name() string  { return "none" }
func (noopProvider) Enabled() bool { return false }
func (noopProvider) Discover(context.Context, string, string, int) ([]ProviderItem, error) {
	return nil, ErrProviderDisabled
}
func (noopProvider) Search(context.Context, string, string, int) ([]ProviderItem, error) {
	return nil, ErrProviderDisabled
}
func (noopProvider) Detail(context.Context, string, int) (ProviderItem, error) {
	return ProviderItem{}, ErrProviderDisabled
}
func (noopProvider) FetchPoster(context.Context, string) ([]byte, string, error) {
	return nil, "", ErrProviderDisabled
}
