package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	"orc/internal/store"
	"orc/internal/torrent"
)

// ErrBadKind возвращается для разделов вне белого списка (movie | tv).
var ErrBadKind = errors.New("неподдерживаемый раздел каталога (ожидается movie или tv)")

// ErrBadScope возвращается для областей поиска вне белого списка.
var ErrBadScope = errors.New("неподдерживаемая область поиска (ожидается all, tmdb, tv, torrents или files)")

// CardSummary — краткая карточка в сетке каталога и в результатах поиска (docs/08 §3).
type CardSummary struct {
	ID            string  `json:"id"`
	Kind          string  `json:"kind"` // movie | tv
	Title         string  `json:"title"`
	Year          int     `json:"year,omitempty"`
	Poster        string  `json:"poster,omitempty"`
	Rating        float64 `json:"rating,omitempty"`
	OverviewShort string  `json:"overviewShort,omitempty"`
	InLibrary     bool    `json:"inLibrary,omitempty"`
}

// SourceItem — доступный для воспроизведения источник внутри карточки (docs/08 §3).
type SourceItem struct {
	Type        string  `json:"type"` // file | torrent
	ID          string  `json:"id,omitempty"`
	Path        string  `json:"path,omitempty"`
	Hash        string  `json:"hash,omitempty"`
	Title       string  `json:"title,omitempty"`
	Seeds       *int    `json:"seeds,omitempty"`
	FileID      int     `json:"fileId,omitempty"`
	Size        int64   `json:"size,omitempty"`
	VCodec      string  `json:"vcodec,omitempty"`
	ACodec      string  `json:"acodec,omitempty"`
	HDR         string  `json:"hdr,omitempty"`
	BitrateMbps int     `json:"bitrateMbps,omitempty"`
	PositionSec float64 `json:"positionSec,omitempty"`
	DurationSec float64 `json:"durationSec,omitempty"`
}

// EpisodeItem — серия внутри сезона сериала.
type EpisodeItem struct {
	N       int          `json:"n"`
	Title   string       `json:"title"`
	Sources []SourceItem `json:"sources"`
}

// SeasonItem — сезон сериала в карточке.
type SeasonItem struct {
	N        int           `json:"n"`
	Episodes []EpisodeItem `json:"episodes"`
}

// CardDetail — полная карточка фильма/сериала (GET /api/v1/catalog/{id}).
type CardDetail struct {
	ID          string       `json:"id"`
	Kind        string       `json:"kind"`
	Title       string       `json:"title"`
	OrigTitle   string       `json:"origTitle,omitempty"`
	Year        int          `json:"year,omitempty"`
	Overview    string       `json:"overview"`
	Poster      string       `json:"poster,omitempty"`
	Backdrop    string       `json:"backdrop,omitempty"`
	RuntimeSec  int          `json:"runtimeSec,omitempty"`
	Rating      float64      `json:"rating,omitempty"`
	PositionSec float64      `json:"positionSec,omitempty"`
	DurationSec float64      `json:"durationSec,omitempty"`
	Progress    float64      `json:"progress,omitempty"`
	Sources     []SourceItem `json:"sources"`
	Seasons     []SeasonItem `json:"seasons,omitempty"`
}

// CategoryResult — страница категории каталога.
type CategoryResult struct {
	Kind     string        `json:"kind"`
	Page     int           `json:"page"`
	Items    []CardSummary `json:"items"`
	Degraded bool          `json:"degraded,omitempty"`
	Warning  string        `json:"warning,omitempty"`
}

// TorrentHit — найденная раздача (из активного TorrServer или Torznab-индексера).
type TorrentHit struct {
	Hash      string   `json:"hash,omitempty"`
	Title     string   `json:"title"`
	Magnet    string   `json:"magnet,omitempty"`
	Size      int64    `json:"size,omitempty"`
	Seeds     *int     `json:"seeds"`
	Quality   string   `json:"quality"`
	Audio     []string `json:"audio,omitempty"`
	InLibrary bool     `json:"inLibrary,omitempty"`
}

// FileHit — найденный локальный файл в библиотеке.
type FileHit struct {
	ID          string `json:"id"`
	MediaItemID string `json:"mediaItemId,omitempty"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Size        int64  `json:"size,omitempty"`
}

// SearchResult — сводный ответ GET /api/v1/search (docs/08 §3).
type SearchResult struct {
	Query    string        `json:"q"`
	Scope    string        `json:"scope"`
	Page     int           `json:"page"`
	TMDB     []CardSummary `json:"tmdb"`
	Torrents []TorrentHit  `json:"torrents"`
	Files    []FileHit     `json:"files"`
	Degraded bool          `json:"degraded,omitempty"`
	Warning  string        `json:"warning,omitempty"`
}

// Service связывает локальную библиотеку SQLite, активные раздачи TorrServer,
// внешний провайдер метаданных (TMDB) и кэш постеров.
type Service struct {
	cfg  *config.Config
	st   *store.Store
	torr torrent.Engine
	lg   *log.Logger
	doer HTTPDoer
}

// NewService создаёт сервис каталога и поиска.
func NewService(cfg *config.Config, st *store.Store, torr torrent.Engine, lg *log.Logger, doer HTTPDoer) *Service {
	if doer == nil {
		doer = &http.Client{Timeout: 6 * time.Second}
	}
	return &Service{cfg: cfg, st: st, torr: torr, lg: lg, doer: doer}
}

func (s *Service) snapshot() *config.Config {
	if s == nil || s.cfg == nil {
		return config.Default()
	}
	snap := s.cfg.Snapshot()
	if snap == nil {
		return config.Default()
	}
	return snap
}

func (s *Service) providerAndCache() (Provider, *PosterCache) {
	snap := s.snapshot()
	prov := NewProvider(snap.Catalog, s.doer)
	cacheDir := snap.Resolve(snap.Catalog.CacheDir)
	return prov, NewPosterCache(cacheDir)
}

// ProviderEnabled сообщает, настроен ли внешний провайдер метаданных.
func (s *Service) ProviderEnabled() bool {
	prov, _ := s.providerAndCache()
	return prov != nil && prov.Enabled()
}

// MatchFile сопоставляет имя файла или раздачи с карточкой каталога, кэшируя постер
// в catalog.cacheDir и обновляя запись в SQLite. При отказе или отсутствии провайдера
// мягко деградирует к локальной карточке без ошибки для экрана.
func (s *Service) MatchFile(ctx context.Context, rawName string) (CardSummary, ParsedName) {
	parsed := ParseFilename(rawName)
	title := parsed.Title
	if title == "" {
		title = strings.TrimSpace(rawName)
	}
	localID := deterministicItemID(parsed.Kind, title, parsed.Year)

	// 1. Проверяем, нет ли уже обогащённой карточки в локальной БД.
	if s.st != nil {
		if existing, err := s.st.Media.Item(ctx, localID); err == nil && existing.Title != "" {
			if existing.PosterLocal != "" && existing.Overview != "" {
				return itemToSummary(existing, true), parsed
			}
		}
	}

	prov, cache := s.providerAndCache()
	card := CardSummary{
		ID:        localID,
		Kind:      parsed.Kind,
		Title:     title,
		Year:      parsed.Year,
		InLibrary: true,
	}

	// 2. Если провайдер включён — ищем совпадение и кэшируем постер.
	if prov != nil && prov.Enabled() && title != "" {
		hits, err := prov.Search(ctx, title, parsed.Kind, 1)
		if err != nil {
			if s.lg != nil {
				s.lg.Warn("каталог: провайдер недоступен при сопоставлении файла", "provider", prov.Name(), "err", err.Error())
			}
		} else if best, ok := pickBestMatch(hits, parsed); ok {
			posterLocal := s.cachePosterBestEffort(ctx, cache, prov, best.PosterRef)
			backdropLocal := s.cachePosterBestEffort(ctx, cache, prov, best.BackdropRef)
			if best.Title != "" {
				card.Title = best.Title
			}
			if best.Year != 0 {
				card.Year = best.Year
			}
			card.Poster = posterLocal
			card.Rating = best.Rating
			card.OverviewShort = truncateRunes(best.Overview, 180)
			if s.st != nil {
				genresJSON := ""
				if len(best.Genres) > 0 {
					if raw, jerr := json.Marshal(best.Genres); jerr == nil {
						genresJSON = string(raw)
					}
				}
				_ = s.st.Media.UpsertItem(ctx, store.MediaItem{
					ID:            localID,
					Kind:          parsed.Kind,
					Title:         card.Title,
					OrigTitle:     best.OrigTitle,
					Year:          card.Year,
					TMDBID:        best.ExternalID,
					Overview:      best.Overview,
					PosterLocal:   posterLocal,
					BackdropLocal: backdropLocal,
					DurationSec:   best.RuntimeSec,
					Rating:        best.Rating,
					GenresJSON:    genresJSON,
				})
			}
			return card, parsed
		}
	}

	// 3. Деградация без провайдера: сохраняем/отдаём аккуратную локальную карточку по разобранному имени.
	if s.st != nil && title != "" {
		_ = s.st.Media.UpsertItem(ctx, store.MediaItem{
			ID:    localID,
			Kind:  parsed.Kind,
			Title: card.Title,
			Year:  card.Year,
		})
	}
	return card, parsed
}

// ListCategory возвращает страницу раздела каталога (movie | tv), совмещая локальную
// библиотеку и внешний провайдер. При отказе провайдера отдаёт локальные карточки (и файлы без карточек).
func (s *Service) ListCategory(ctx context.Context, kind, genre string, page, perPage int) (CategoryResult, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind != "movie" && kind != "tv" {
		return CategoryResult{}, ErrBadKind
	}
	if page < 1 {
		page = 1
	}
	if perPage <= 0 || perPage > 50 {
		perPage = 20
	}
	res := CategoryResult{
		Kind:  kind,
		Page:  page,
		Items: []CardSummary{},
	}

	seenIDs := map[string]bool{}
	seenTMDB := map[int]bool{}
	seenNorm := map[string]bool{}
	offset := (page - 1) * perPage

	// 1. Локальная библиотека (media_item) всегда доступна даже без интернета и ключей.
	if s.st != nil {
		localItems, err := s.st.Media.List(ctx, kind, perPage, offset)
		if err == nil {
			for _, m := range localItems {
				if genre != "" && !matchesGenre(m.GenresJSON, genre) {
					continue
				}
				sum := itemToSummary(m, true)
				res.Items = append(res.Items, sum)
				seenIDs[sum.ID] = true
				if m.TMDBID > 0 {
					seenTMDB[m.TMDBID] = true
				}
				seenNorm[normKey(m.Title, m.Year)] = true
			}
		}
		// Если в media_item пусто, но на диске уже зарегистрированы media_source без карточек —
		// строим карточки прямо из файлов, чтобы экран не пустовал.
		if len(res.Items) == 0 && page == 1 && genre == "" {
			if srcs, serr := s.st.Media.RecentSources(ctx, "file", perPage); serr == nil {
				for _, src := range srcs {
					p := ParseFilename(src.Path)
					if p.Kind != kind || p.Title == "" {
						continue
					}
					id := src.MediaItemID
					if id == "" {
						id = "src_" + src.ID
					}
					if seenIDs[id] {
						continue
					}
					seenIDs[id] = true
					res.Items = append(res.Items, CardSummary{
						ID:        id,
						Kind:      kind,
						Title:     p.Title,
						Year:      p.Year,
						InLibrary: true,
					})
				}
			}
		}
	}

	// 2. Дополняем карточками внешнего провайдера (если включён).
	prov, cache := s.providerAndCache()
	if prov == nil || !prov.Enabled() {
		res.Degraded = true
		res.Warning = "внешний каталог не настроен — показаны элементы локальной библиотеки"
		return res, nil
	}

	extItems, err := prov.Discover(ctx, kind, genre, page)
	if err != nil {
		res.Degraded = true
		res.Warning = "провайдер каталога недоступен — показаны элементы локальной библиотеки"
		if s.lg != nil {
			s.lg.Warn("каталог: ошибка получения страницы провайдера", "kind", kind, "page", page, "err", err.Error())
		}
		return res, nil
	}

	for _, ext := range extItems {
		if len(res.Items) >= perPage {
			break
		}
		if ext.ExternalID > 0 && seenTMDB[ext.ExternalID] {
			continue
		}
		if seenNorm[normKey(ext.Title, ext.Year)] {
			continue
		}
		card := s.persistOrConvertProviderItem(ctx, cache, prov, ext)
		if seenIDs[card.ID] {
			continue
		}
		seenIDs[card.ID] = true
		if ext.ExternalID > 0 {
			seenTMDB[ext.ExternalID] = true
		}
		seenNorm[normKey(ext.Title, ext.Year)] = true
		res.Items = append(res.Items, card)
	}
	return res, nil
}

// GetCard возвращает полную карточку фильма/сериала вместе с локальными файлами,
// подходящими раздачами TorrServer, сезонами и прогрессом просмотра.
func (s *Service) GetCard(ctx context.Context, id string) (CardDetail, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return CardDetail{}, store.ErrNotFound
	}

	prov, cache := s.providerAndCache()

	// Fallback-карточка для одиночного файла без media_item (src_<sourceID>).
	if strings.HasPrefix(id, "src_") && s.st != nil {
		srcID := strings.TrimPrefix(id, "src_")
		src, err := s.st.Media.Source(ctx, srcID)
		if err != nil {
			return CardDetail{}, store.ErrNotFound
		}
		p := ParseFilename(src.Path)
		return CardDetail{
			ID:      id,
			Kind:    p.Kind,
			Title:   firstNonEmpty(p.Title, filepath.Base(src.Path)),
			Year:    p.Year,
			Sources: []SourceItem{sourceFromDB(src)},
		}, nil
	}

	var item store.MediaItem
	foundLocal := false
	if s.st != nil {
		if m, err := s.st.Media.Item(ctx, id); err == nil {
			item = m
			foundLocal = true
		}
	}

	// Карточка из внешнего провайдера вида tmdb_movie_123 / tmdb_tv_456.
	if !foundLocal {
		if kind, extID, ok := parseTMDBCardID(id); ok {
			if s.st != nil {
				if m, err := s.st.Media.ByTMDBID(ctx, kind, extID); err == nil {
					item = m
					foundLocal = true
				}
			}
			if !foundLocal && prov != nil && prov.Enabled() {
				ext, err := prov.Detail(ctx, kind, extID)
				if err == nil && ext.Title != "" {
					poster := s.cachePosterBestEffort(ctx, cache, prov, ext.PosterRef)
					backdrop := s.cachePosterBestEffort(ctx, cache, prov, ext.BackdropRef)
					item = store.MediaItem{
						ID:            id,
						Kind:          kind,
						Title:         ext.Title,
						OrigTitle:     ext.OrigTitle,
						Year:          ext.Year,
						TMDBID:        ext.ExternalID,
						Overview:      ext.Overview,
						PosterLocal:   poster,
						BackdropLocal: backdrop,
						DurationSec:   ext.RuntimeSec,
						Rating:        ext.Rating,
					}
					if s.st != nil {
						_ = s.st.Media.UpsertItem(ctx, item)
					}
					foundLocal = true
				}
			}
		}
	}

	if !foundLocal {
		return CardDetail{}, store.ErrNotFound
	}

	// Ленивое дообогащение карточки из провайдера, если локальный скан создал запись без описания/постера.
	if (item.Overview == "" || item.PosterLocal == "") && prov != nil && prov.Enabled() {
		if item.TMDBID > 0 {
			if ext, err := prov.Detail(ctx, item.Kind, item.TMDBID); err == nil {
				s.mergeExternalIntoItem(ctx, cache, prov, &item, ext)
			}
		} else if hits, err := prov.Search(ctx, item.Title, item.Kind, 1); err == nil {
			if best, ok := pickBestMatch(hits, ParsedName{Title: item.Title, Year: item.Year, Kind: item.Kind}); ok {
				s.mergeExternalIntoItem(ctx, cache, prov, &item, best)
			}
		}
	}

	detail := CardDetail{
		ID:         item.ID,
		Kind:       firstNonEmpty(item.Kind, "movie"),
		Title:      item.Title,
		OrigTitle:  item.OrigTitle,
		Year:       item.Year,
		Overview:   item.Overview,
		Poster:     item.PosterLocal,
		Backdrop:   item.BackdropLocal,
		RuntimeSec: item.DurationSec,
		Rating:     item.Rating,
		Sources:    []SourceItem{},
	}

	// Собираем локальные источники из БД + позицию просмотра для «Продолжить».
	posBySource := map[string]store.Playback{}
	if s.st != nil {
		if cont, err := s.st.Playback.Continue(ctx, 50); err == nil {
			for _, p := range cont {
				if p.MediaSourceID != "" {
					posBySource[p.MediaSourceID] = p
				}
				if p.MediaItemID == item.ID && p.PositionSec > detail.PositionSec {
					detail.PositionSec = p.PositionSec
					detail.DurationSec = p.DurationSec
					if p.DurationSec > 0 {
						detail.Progress = p.PositionSec / p.DurationSec
					}
				}
			}
		}
		if dbSrcs, err := s.st.Media.Sources(ctx, item.ID); err == nil {
			for _, src := range dbSrcs {
				if src.Missing {
					continue
				}
				si := sourceFromDB(src)
				if p, ok := posBySource[src.ID]; ok {
					si.PositionSec = p.PositionSec
					si.DurationSec = p.DurationSec
					if si.PositionSec > detail.PositionSec {
						detail.PositionSec = si.PositionSec
						detail.DurationSec = si.DurationSec
						if p.DurationSec > 0 {
							detail.Progress = p.PositionSec / p.DurationSec
						}
					}
				}
				detail.Sources = append(detail.Sources, si)
			}
		}
	}

	// Подмешиваем подходящие по названию активные раздачи из TorrServer (если ещё не привязаны в БД).
	seenHashes := map[string]bool{}
	for _, si := range detail.Sources {
		if si.Hash != "" {
			seenHashes[strings.ToLower(si.Hash)] = true
		}
	}
	if s.torr != nil {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		torrs, err := s.torr.List(tctx)
		cancel()
		if err == nil {
			targetNorm := NormalizeTitle(item.Title)
			targetOrig := NormalizeTitle(item.OrigTitle)
			for _, t := range torrs {
				if seenHashes[strings.ToLower(t.Hash)] {
					continue
				}
				tp := ParseFilename(t.Title)
				tn := NormalizeTitle(tp.Title)
				if tn == "" || (tn != targetNorm && (targetOrig == "" || tn != targetOrig)) {
					continue
				}
				if item.Year > 0 && tp.Year > 0 && item.Year != tp.Year {
					continue
				}
				seeds := t.Seeds
				bestID, bestSize := largestTorrentFile(t.Files)
				detail.Sources = append(detail.Sources, SourceItem{
					Type:   "torrent",
					Hash:   t.Hash,
					Title:  t.Title,
					Seeds:  &seeds,
					FileID: bestID,
					Size:   bestSize,
				})
				seenHashes[strings.ToLower(t.Hash)] = true
			}
		}
	}

	if detail.Kind == "tv" && len(detail.Sources) > 0 {
		detail.Seasons = buildSeasons(detail.Sources)
	}
	return detail, nil
}

// Search выполняет единый поиск по каталогу (локальная БД + внешний провайдер),
// торрентам (активные раздачи TorrServer + Torznab-индексеры) и локальным файлам.
func (s *Service) Search(ctx context.Context, query, scope string, page, perPage int) (SearchResult, error) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "all", "tmdb", "movie", "tv", "torrents", "files":
	default:
		return SearchResult{}, ErrBadScope
	}
	if page < 1 {
		page = 1
	}
	if perPage <= 0 || perPage > 50 {
		perPage = 20
	}

	q := strings.TrimSpace(query)
	res := SearchResult{
		Query:    q,
		Scope:    scope,
		Page:     page,
		TMDB:     []CardSummary{},
		Torrents: []TorrentHit{},
		Files:    []FileHit{},
	}
	if q == "" {
		return res, nil
	}

	wantCatalog := scope == "all" || scope == "tmdb" || scope == "movie" || scope == "tv"
	wantTorrents := scope == "all" || scope == "torrents"
	wantFiles := scope == "all" || scope == "files"

	if wantCatalog {
		kindFilter := ""
		if scope == "movie" || scope == "tv" {
			kindFilter = scope
		} else if scope == "tmdb" {
			// Вкладка «Фильмы» в клиенте ТВ передаёт scope=tmdb (docs/08 §3).
			kindFilter = ""
		}
		cards, degraded, warn := s.searchCatalog(ctx, q, kindFilter, page, perPage)
		res.TMDB = cards
		if degraded {
			res.Degraded = true
			res.Warning = warn
		}
	}

	if wantTorrents {
		res.Torrents = s.searchTorrents(ctx, q, page, perPage)
	}

	if wantFiles {
		res.Files = s.searchFiles(ctx, q, page, perPage)
	}

	return res, nil
}

func (s *Service) searchCatalog(ctx context.Context, q, kind string, page, perPage int) ([]CardSummary, bool, string) {
	var merged []CardSummary
	seenID := map[string]bool{}
	seenTMDB := map[int]bool{}
	seenNorm := map[string]bool{}

	if s.st != nil {
		if locals, err := s.st.Media.SearchItems(ctx, q, kind, 100); err == nil {
			for _, m := range locals {
				sum := itemToSummary(m, true)
				merged = append(merged, sum)
				seenID[sum.ID] = true
				if m.TMDBID > 0 {
					seenTMDB[m.TMDBID] = true
				}
				seenNorm[normKey(m.Title, m.Year)] = true
			}
		}
	}

	prov, cache := s.providerAndCache()
	degraded := false
	warn := ""
	if prov != nil && prov.Enabled() {
		exts, err := prov.Search(ctx, q, kind, page)
		if err != nil {
			degraded = true
			warn = "внешний поиск недоступен — показаны совпадения из локальной библиотеки"
		} else {
			for _, ext := range exts {
				if ext.ExternalID > 0 && seenTMDB[ext.ExternalID] {
					continue
				}
				if seenNorm[normKey(ext.Title, ext.Year)] {
					continue
				}
				card := s.persistOrConvertProviderItem(ctx, cache, prov, ext)
				if seenID[card.ID] {
					continue
				}
				seenID[card.ID] = true
				if ext.ExternalID > 0 {
					seenTMDB[ext.ExternalID] = true
				}
				seenNorm[normKey(ext.Title, ext.Year)] = true
				merged = append(merged, card)
			}
		}
	}

	// Если внешний провайдер вернул свою страницу (page > 1), а локальных совпадений меньше смещения —
	// корректно нарезаем объединённый список для локальной части.
	start := (page - 1) * perPage
	if prov != nil && prov.Enabled() && !degraded && page > 1 {
		// Внешний провайдер уже отдал page-ю страницу; оставляем до perPage элементов.
		if len(merged) > perPage {
			merged = merged[len(merged)-perPage:]
		}
		return merged, degraded, warn
	}
	return paginateSlice(merged, start, perPage), degraded, warn
}

func (s *Service) searchTorrents(ctx context.Context, q string, page, perPage int) []TorrentHit {
	qLow := strings.ToLower(q)
	var hits []TorrentHit
	seenHash := map[string]bool{}

	// 1. Уже добавленные раздачи в TorrServer.
	if s.torr != nil {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		list, err := s.torr.List(tctx)
		cancel()
		if err == nil {
			for _, t := range list {
				if !strings.Contains(strings.ToLower(t.Title), qLow) && !strings.Contains(strings.ToLower(t.Hash), qLow) {
					continue
				}
				p := ParseFilename(t.Title)
				seeds := t.Seeds
				_, sz := largestTorrentFile(t.Files)
				hits = append(hits, TorrentHit{
					Hash:      t.Hash,
					Title:     t.Title,
					Magnet:    "magnet:?xt=urn:btih:" + t.Hash,
					Size:      sz,
					Seeds:     &seeds,
					Quality:   p.Resolution,
					Audio:     p.Audio,
					InLibrary: true,
				})
				seenHash[strings.ToLower(t.Hash)] = true
			}
		}
	}

	// 2. Внешние Torznab-индексеры (Jackett / Prowlarr), если заданы в config.search.torznab.
	snap := s.snapshot()
	for _, idx := range snap.Search.Torznab {
		if strings.TrimSpace(idx.URL) == "" {
			continue
		}
		extHits := s.queryTorznab(ctx, idx, q)
		for _, h := range extHits {
			if h.Hash != "" && seenHash[strings.ToLower(h.Hash)] {
				continue
			}
			if h.Hash != "" {
				seenHash[strings.ToLower(h.Hash)] = true
			}
			hits = append(hits, h)
		}
	}

	start := (page - 1) * perPage
	return paginateSlice(hits, start, perPage)
}

func (s *Service) searchFiles(ctx context.Context, q string, page, perPage int) []FileHit {
	if s.st == nil {
		return []FileHit{}
	}
	srcs, err := s.st.Media.SearchFileSources(ctx, q, 200)
	if err != nil {
		return []FileHit{}
	}
	hits := make([]FileHit, 0, len(srcs))
	for _, src := range srcs {
		norm := strings.ReplaceAll(src.Path, `\`, `/`)
		dirPath := path.Dir(norm)
		if strings.Contains(src.Path, `\`) {
			dirPath = strings.ReplaceAll(dirPath, `/`, `\`)
		}
		hits = append(hits, FileHit{
			ID:          src.ID,
			MediaItemID: src.MediaItemID,
			Name:        path.Base(norm),
			Path:        dirPath,
			Size:        src.Size,
		})
	}
	start := (page - 1) * perPage
	return paginateSlice(hits, start, perPage)
}

type torznabRSS struct {
	Channel struct {
		Items []struct {
			Title     string `xml:"title"`
			Link      string `xml:"link"`
			Size      int64  `xml:"size"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
			} `xml:"enclosure"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"item"`
	} `xml:"channel"`
}

func (s *Service) queryTorznab(ctx context.Context, idx config.TorznabIndexer, q string) []TorrentHit {
	u, err := url.Parse(strings.TrimSpace(idx.URL))
	if err != nil {
		return nil
	}
	vals := u.Query()
	vals.Set("t", "search")
	vals.Set("q", q)
	if idx.APIKey != "" {
		vals.Set("apikey", idx.APIKey)
	}
	u.RawQuery = vals.Encode()

	tctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return nil
	}
	req = req.WithContext(tctx)
	resp, err := s.doer.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var rss torznabRSS
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rss); err != nil {
		return nil
	}
	var out []TorrentHit
	for _, it := range rss.Channel.Items {
		p := ParseFilename(it.Title)
		var seeds *int
		var hash, magnet string
		sz := it.Size
		if sz == 0 {
			sz = it.Enclosure.Length
		}
		if strings.HasPrefix(it.Link, "magnet:") {
			magnet = it.Link
		} else if strings.HasPrefix(it.Enclosure.URL, "magnet:") {
			magnet = it.Enclosure.URL
		}
		for _, a := range it.Attrs {
			switch strings.ToLower(a.Name) {
			case "seeders":
				if n, nerr := strconv.Atoi(a.Value); nerr == nil {
					v := n
					seeds = &v
				}
			case "infohash":
				hash = strings.ToLower(strings.TrimSpace(a.Value))
			case "magneturl":
				if magnet == "" {
					magnet = strings.TrimSpace(a.Value)
				}
			}
		}
		if magnet == "" && hash != "" {
			magnet = "magnet:?xt=urn:btih:" + hash
		}
		out = append(out, TorrentHit{
			Hash:    hash,
			Title:   it.Title,
			Magnet:  magnet,
			Size:    sz,
			Seeds:   seeds,
			Quality: p.Resolution,
			Audio:   p.Audio,
		})
	}
	return out
}

func (s *Service) persistOrConvertProviderItem(ctx context.Context, cache *PosterCache, prov Provider, ext ProviderItem) CardSummary {
	kind := firstNonEmpty(ext.Kind, "movie")
	inLib := false
	cardID := fmt.Sprintf("tmdb_%s_%d", kind, ext.ExternalID)
	if s.st != nil && ext.ExternalID > 0 {
		if existing, err := s.st.Media.ByTMDBID(ctx, kind, ext.ExternalID); err == nil {
			cardID = existing.ID
			inLib = true
		}
	}
	posterLocal := s.cachePosterBestEffort(ctx, cache, prov, ext.PosterRef)
	return CardSummary{
		ID:            cardID,
		Kind:          kind,
		Title:         ext.Title,
		Year:          ext.Year,
		Poster:        posterLocal,
		Rating:        ext.Rating,
		OverviewShort: truncateRunes(ext.Overview, 180),
		InLibrary:     inLib,
	}
}

func (s *Service) mergeExternalIntoItem(ctx context.Context, cache *PosterCache, prov Provider, item *store.MediaItem, ext ProviderItem) {
	if ext.Overview != "" && item.Overview == "" {
		item.Overview = ext.Overview
	}
	if ext.OrigTitle != "" && item.OrigTitle == "" {
		item.OrigTitle = ext.OrigTitle
	}
	if ext.Year != 0 && item.Year == 0 {
		item.Year = ext.Year
	}
	if ext.ExternalID != 0 && item.TMDBID == 0 {
		item.TMDBID = ext.ExternalID
	}
	if ext.Rating != 0 && item.Rating == 0 {
		item.Rating = ext.Rating
	}
	if ext.RuntimeSec != 0 && item.DurationSec == 0 {
		item.DurationSec = ext.RuntimeSec
	}
	if item.PosterLocal == "" && ext.PosterRef != "" {
		item.PosterLocal = s.cachePosterBestEffort(ctx, cache, prov, ext.PosterRef)
	}
	if item.BackdropLocal == "" && ext.BackdropRef != "" {
		item.BackdropLocal = s.cachePosterBestEffort(ctx, cache, prov, ext.BackdropRef)
	}
	if s.st != nil {
		_ = s.st.Media.UpsertItem(ctx, *item)
	}
}

func (s *Service) cachePosterBestEffort(ctx context.Context, cache *PosterCache, prov Provider, ref string) string {
	if strings.TrimSpace(ref) == "" || cache == nil || prov == nil {
		return ""
	}
	tctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	name, err := cache.Ensure(tctx, ref, prov.FetchPoster)
	if err != nil {
		return ""
	}
	return name
}

func itemToSummary(m store.MediaItem, inLib bool) CardSummary {
	return CardSummary{
		ID:            m.ID,
		Kind:          firstNonEmpty(m.Kind, "movie"),
		Title:         m.Title,
		Year:          m.Year,
		Poster:        m.PosterLocal,
		Rating:        m.Rating,
		OverviewShort: truncateRunes(m.Overview, 180),
		InLibrary:     inLib,
	}
}

func sourceFromDB(src store.MediaSource) SourceItem {
	mbps := 0
	if src.BitrateKbps > 0 {
		mbps = (src.BitrateKbps + 500) / 1000
	}
	typ := src.Type
	if typ == "" {
		typ = "file"
	}
	return SourceItem{
		Type:        typ,
		ID:          src.ID,
		Path:        src.Path,
		Hash:        src.TorrentHash,
		FileID:      src.FileIndex,
		Size:        src.Size,
		VCodec:      src.VCodec,
		ACodec:      src.ACodec,
		HDR:         src.HDR,
		BitrateMbps: mbps,
	}
}

func buildSeasons(sources []SourceItem) []SeasonItem {
	bySeason := map[int]map[int]*EpisodeItem{}
	for _, src := range sources {
		ref := src.Path
		if ref == "" {
			ref = src.Title
		}
		p := ParseFilename(ref)
		sNum := p.Season
		eNum := p.Episode
		if sNum <= 0 {
			sNum = 1
		}
		if eNum <= 0 {
			eNum = 1
		}
		if bySeason[sNum] == nil {
			bySeason[sNum] = map[int]*EpisodeItem{}
		}
		ep := bySeason[sNum][eNum]
		if ep == nil {
			ep = &EpisodeItem{
				N:     eNum,
				Title: fmt.Sprintf("Серия %d", eNum),
			}
			bySeason[sNum][eNum] = ep
		}
		ep.Sources = append(ep.Sources, src)
	}
	var sNums []int
	for sNum := range bySeason {
		sNums = append(sNums, sNum)
	}
	sort.Ints(sNums)
	out := make([]SeasonItem, 0, len(sNums))
	for _, sNum := range sNums {
		var eNums []int
		for eNum := range bySeason[sNum] {
			eNums = append(eNums, eNum)
		}
		sort.Ints(eNums)
		eps := make([]EpisodeItem, 0, len(eNums))
		for _, eNum := range eNums {
			eps = append(eps, *bySeason[sNum][eNum])
		}
		out = append(out, SeasonItem{N: sNum, Episodes: eps})
	}
	return out
}

func pickBestMatch(hits []ProviderItem, parsed ParsedName) (ProviderItem, bool) {
	if len(hits) == 0 {
		return ProviderItem{}, false
	}
	target := NormalizeTitle(parsed.Title)
	for _, h := range hits {
		if parsed.Year > 0 && h.Year == parsed.Year {
			if NormalizeTitle(h.Title) == target || NormalizeTitle(h.OrigTitle) == target {
				return h, true
			}
		}
	}
	if parsed.Year > 0 {
		for _, h := range hits {
			if h.Year == parsed.Year {
				return h, true
			}
		}
	}
	return hits[0], true
}

func parseTMDBCardID(id string) (string, int, bool) {
	if !strings.HasPrefix(id, "tmdb_") {
		return "", 0, false
	}
	parts := strings.Split(id, "_")
	if len(parts) != 3 {
		return "", 0, false
	}
	kind := parts[1]
	if kind != "movie" && kind != "tv" {
		return "", 0, false
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return kind, n, true
}

func deterministicItemID(kind, title string, year int) string {
	key := kind + ":" + NormalizeTitle(title) + ":" + strconv.Itoa(year)
	sum := sha256.Sum256([]byte(key))
	return "m_" + hex.EncodeToString(sum[:6])
}

func normKey(title string, year int) string {
	return NormalizeTitle(title) + ":" + strconv.Itoa(year)
}

func matchesGenre(genresJSON, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return true
	}
	return strings.Contains(strings.ToLower(genresJSON), want)
}

func largestTorrentFile(files []torrent.FileInfo) (int, int64) {
	bestID := 0
	var bestSize int64
	for _, f := range files {
		if f.Size > bestSize {
			bestSize = f.Size
			bestID = f.ID
		}
	}
	return bestID, bestSize
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max || max <= 1 {
		return s
	}
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func paginateSlice[T any](items []T, start, limit int) []T {
	if start >= len(items) || start < 0 {
		return []T{}
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	out := make([]T, end-start)
	copy(out, items[start:end])
	return out
}
