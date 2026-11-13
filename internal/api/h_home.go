package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"orc/internal/fsmedia"
	"orc/internal/store"
)

// errNoStore — хранилище не инициализировано (не должно случаться в проде).
var errNoStore = errors.New("хранилище не инициализировано")

// defaultHomeSectionLimit — лимит элементов на каждую полку по умолчанию (P-17).
const defaultHomeSectionLimit = 20

// handleHome — GET /api/v1/home?limit=20: единый список «что посмотреть»
// (continue, torrents, files, online).
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.d.Store == nil {
		s.writeError(w, r, errInternal(errNoStore))
		return
	}

	limit := queryInt(r, "limit", defaultHomeSectionLimit, 1, 100)

	cont := ensureHomeSlice(s.homeContinue(ctx, limit))
	torr := ensureHomeSlice(s.homeTorrents(ctx, limit))
	files := ensureHomeSlice(s.homeFiles(ctx, limit))
	online := ensureHomeSlice(s.homeOnline(ctx, limit))

	resp := HomeResponse{
		Limit:    limit,
		Continue: cont,
		Torrents: torr,
		Files:    files,
		Online:   online,
		Sections: []HomeSection{
			{ID: "continue", Title: "Продолжить", Items: cont},
			{ID: "torrents", Title: "Раздачи", Items: torr},
			{ID: "files", Title: "Файлы на ПК", Items: files},
			{ID: "online", Title: "Онлайн", Items: online},
		},
		Status: s.homeStatus(ctx),
	}
	writeJSON(w, http.StatusOK, resp)
}

func ensureHomeSlice(items []HomeItem) []HomeItem {
	if items == nil {
		return []HomeItem{}
	}
	return items
}

// homeContinue — «Продолжить»: незакрытые сессии с позицией > 30 с.
func (s *Server) homeContinue(ctx context.Context, limit int) []HomeItem {
	items, err := s.d.Store.Playback.Continue(ctx, limit)
	if err != nil {
		return []HomeItem{}
	}
	out := make([]HomeItem, 0, len(items))
	for _, p := range items {
		out = append(out, s.homeItemFromPlayback(ctx, p))
	}
	return out
}

// homeSourceFromMediaSource строит единое поле source для HomeItem и LibraryItem.
func homeSourceFromMediaSource(src store.MediaSource) *HomeSourceDTO {
	switch src.Type {
	case "torrent":
		if src.TorrentHash == "" {
			return nil
		}
		return &HomeSourceDTO{
			Type:   "torrent",
			ID:     src.ID,
			Hash:   src.TorrentHash,
			FileID: src.FileIndex,
		}
	case "online":
		if src.Path == "" {
			return nil
		}
		return &HomeSourceDTO{
			Type: "online",
			ID:   src.ID,
			URL:  src.Path,
		}
	default:
		if src.ID == "" {
			return nil
		}
		return &HomeSourceDTO{
			Type: "file",
			ID:   src.ID,
		}
	}
}

// homeItemFromPlayback превращает запись истории в карточку, по которой можно
// сразу продолжить просмотр: у файла — по mediaSourceId, у раздачи — по hash+fileId,
// у онлайна — по url.
func (s *Server) homeItemFromPlayback(ctx context.Context, p store.Playback) HomeItem {
	id := p.MediaItemID
	if id == "" {
		id = p.MediaSourceID
	}
	item := HomeItem{
		ID: id, MediaID: p.MediaItemID, Kind: "media",
		PositionSec: p.PositionSec, DurationSec: p.DurationSec,
	}
	if p.DurationSec > 0 {
		item.Progress = p.PositionSec / p.DurationSec
	}
	if p.MediaItemID != "" {
		if m, err := s.d.Store.Media.Item(ctx, p.MediaItemID); err == nil {
			item.Title = m.Title
			item.Year = m.Year
			item.Poster = m.PosterLocal
			if item.DurationSec == 0 {
				item.DurationSec = float64(m.DurationSec)
			}
		}
	}
	if p.MediaSourceID != "" {
		if src, err := s.d.Store.Media.Source(ctx, p.MediaSourceID); err == nil {
			item.SourceID = src.ID
			item.Path = src.Path
			item.Source = homeSourceFromMediaSource(src)
			if item.ID == "" {
				item.ID = src.ID
			}
			switch src.Type {
			case "torrent":
				item.Kind = "torrent"
				item.Hash = src.TorrentHash
				item.FileID = src.FileIndex
				item.Playable = src.TorrentHash != "" && src.FileIndex > 0
				if item.Title == "" {
					item.Title = torrentTitle(src.Path)
				}
			case "online":
				item.Kind = "online"
				item.URL = src.Path
				item.Playable = src.Path != ""
				if item.Title == "" {
					item.Title = src.Path
				}
			default:
				item.Kind = "file"
				item.Playable = src.ID != ""
				if item.Title == "" {
					item.Title = torrentTitle(src.Path)
				}
			}
		}
	}
	if item.Title == "" {
		item.Title = "Без названия"
	}
	if item.PositionSec > 0 {
		item.Badge = formatClock(item.PositionSec)
	}
	return item
}

// homeProbeTimeout — сколько «Главная» ждёт TorrServer.
const homeProbeTimeout = 2500 * time.Millisecond

// homeTorrents — активные раздачи TorrServer.
func (s *Server) homeTorrents(ctx context.Context, limit int) []HomeItem {
	if s.d.Torrent == nil {
		return []HomeItem{}
	}
	ctx, cancel := context.WithTimeout(ctx, homeProbeTimeout)
	defer cancel()
	list, err := s.d.Torrent.List(ctx)
	if err != nil {
		return []HomeItem{}
	}
	out := make([]HomeItem, 0, len(list))
	for i, t := range list {
		if i >= limit {
			break
		}
		fileID := 0
		playable := false
		if len(t.Files) == 1 {
			fileID = t.Files[0].ID
			playable = fileID > 0
		}
		out = append(out, HomeItem{
			ID:       t.Hash,
			Title:    t.Title,
			Kind:     "torrent",
			Hash:     t.Hash,
			FileID:   fileID,
			Playable: playable,
			Progress: t.Progress,
			Badge:    formatPercent(t.Progress),
			Source: &HomeSourceDTO{
				Type:   "torrent",
				Hash:   t.Hash,
				FileID: fileID,
			},
		})
	}
	return out
}

// homeFiles — недавние файлы из каталога (после скана; docs/06 §4).
func (s *Server) homeFiles(ctx context.Context, limit int) []HomeItem {
	sources, err := s.d.Store.Media.RecentSources(ctx, "file", limit)
	if err != nil {
		return []HomeItem{}
	}
	out := make([]HomeItem, 0, len(sources))
	for _, src := range sources {
		id := src.MediaItemID
		if id == "" {
			id = src.ID
		}
		item := HomeItem{
			ID: id, MediaID: src.MediaItemID, Kind: "file",
			SourceID: src.ID, Path: src.Path, Size: src.Size,
			Playable: src.ID != "",
			Title:    torrentTitle(src.Path),
			Source: &HomeSourceDTO{
				Type: "file",
				ID:   src.ID,
			},
		}
		if src.MediaItemID != "" {
			if m, err := s.d.Store.Media.Item(ctx, src.MediaItemID); err == nil && m.Title != "" {
				item.Title = m.Title
				item.Year = m.Year
				item.Poster = m.PosterLocal
				item.DurationSec = float64(m.DurationSec)
			}
		}
		out = append(out, item)
	}
	return out
}

// homeOnline — открытые вкладки фонового браузера и недавние онлайн-источники (Sprint 9).
func (s *Server) homeOnline(ctx context.Context, limit int) []HomeItem {
	seen := map[string]bool{}
	out := []HomeItem{}
	if s.browser != nil {
		for _, tab := range s.browser.List() {
			if len(out) >= limit {
				break
			}
			badge := tab.Extraction.State
			if tab.Extraction.Quality != "" {
				badge = tab.Extraction.Quality
			}
			title := strings.TrimSpace(tab.Title)
			if title == "" {
				title = tab.URL
			}
			seen[tab.URL] = true
			out = append(out, HomeItem{
				ID:          tab.ID,
				Title:       title,
				Kind:        "online",
				BrowserID:   tab.ID,
				URL:         tab.URL,
				Playable:    tab.Extraction.State == "ready",
				DurationSec: tab.DurationSec,
				Badge:       badge,
				Source: &HomeSourceDTO{
					Type:      "online",
					BrowserID: tab.ID,
					URL:       tab.URL,
				},
			})
		}
	}
	if s.d.Store != nil && len(out) < limit {
		if sources, err := s.d.Store.Media.RecentSources(ctx, "online", limit); err == nil {
			for _, src := range sources {
				if len(out) >= limit || src.Path == "" || seen[src.Path] {
					continue
				}
				seen[src.Path] = true
				id := src.MediaItemID
				if id == "" {
					id = src.ID
				}
				item := HomeItem{
					ID:       id,
					MediaID:  src.MediaItemID,
					SourceID: src.ID,
					Kind:     "online",
					URL:      src.Path,
					Playable: true,
					Title:    src.Path,
					Badge:    "online",
					Source: &HomeSourceDTO{
						Type: "online",
						ID:   src.ID,
						URL:  src.Path,
					},
				}
				if src.MediaItemID != "" {
					if m, merr := s.d.Store.Media.Item(ctx, src.MediaItemID); merr == nil && m.Title != "" {
						item.Title = m.Title
						item.Poster = m.PosterLocal
						item.DurationSec = float64(m.DurationSec)
					}
				}
				out = append(out, item)
			}
		}
	}
	return out
}

// homeStatus собирает причины пустоты.
func (s *Server) homeStatus(ctx context.Context) HomeStatus {
	st := HomeStatus{
		TorrServer: s.torrentState(ctx),
		FileRoots:  []string{},
		Catalog:    s.catalog != nil && s.catalog.ProviderEnabled(),
	}
	if s.d.Files != nil {
		if roots := s.d.Files.Roots(); len(roots) > 0 {
			st.FileRoots = roots
		}
	}
	if n, err := s.d.Store.Media.CountSources(ctx, "file"); err == nil {
		st.Sources = n
	}
	if st.TorrServer != "ok" {
		if st.TorrServer == "unknown" {
			st.Hints = append(st.Hints, "торрент-мотор не настроен в конфиге (torrserver)")
		} else {
			st.Hints = append(st.Hints, "TorrServer не запущен на ПК — раздачи недоступны (запустите службу torrserver)")
		}
	}
	if len(st.FileRoots) == 0 {
		st.Hints = append(st.Hints, "не заданы папки с фильмами: веб-морда → «Файлы» → папки (files.roots)")
	} else if st.Sources == 0 {
		st.Hints = append(st.Hints, "папки заданы, но каталог пуст: нажмите «Пересканировать» в веб-морде")
	}
	return st
}

// torrentState — состояние TorrServer одним словом (ok | degraded | down | unknown).
func (s *Server) torrentState(ctx context.Context) string {
	if s.d.Torrent == nil {
		return "unknown"
	}
	ctx, cancel := context.WithTimeout(ctx, homeProbeTimeout)
	defer cancel()
	if err := s.d.Torrent.Health(ctx); err == nil {
		return "ok"
	}
	return "degraded"
}

// torrentTitle — имя файла без расширения, пригодное для показа человеку.
func torrentTitle(path string) string {
	if path == "" {
		return ""
	}
	title, _ := fsmedia.ParseName(filepath.Base(strings.ReplaceAll(path, "\\", "/")))
	return title
}

// formatPercent — «45 %» для бейджа карточки.
func formatPercent(p float64) string {
	if p <= 0 {
		return ""
	}
	return itoa(int(p*100)) + " %"
}

// formatClock — «1:05:30» для позиции просмотра.
func formatClock(sec float64) string {
	total := int(sec)
	h, m, s2 := total/3600, (total%3600)/60, total%60
	if h > 0 {
		return itoa(h) + ":" + twoDigits(m) + ":" + twoDigits(s2)
	}
	return itoa(m) + ":" + twoDigits(s2)
}

func twoDigits(v int) string {
	if v < 10 {
		return "0" + itoa(v)
	}
	return itoa(v)
}
