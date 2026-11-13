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

// HomeResponse — GET /api/v1/home (docs/08 §3).
//
// Раньше эндпоинт был заглушкой 501, и клиент собирал «Главную» из трёх запросов,
// показывая пустой экран без объяснения. Теперь сервер сам отдаёт секции и,
// главное, Status — честные причины пустоты (нет TorrServer, не заданы папки,
// каталог ещё в разработке), чтобы на ТВ было написано, что делать.
type HomeResponse struct {
	Sections []HomeSection `json:"sections"`
	Status   HomeStatus    `json:"status"`
}

// HomeSection — полка «Главной».
type HomeSection struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Items []HomeItem `json:"items"`
}

// HomeItem — карточка на полке. kind говорит клиенту, чем её открывать:
// file → ORC.playback.start({type:'file', id: sourceId});
// torrent → ORC.playback.start({type:'torrent', hash, fileId});
// media → карточка каталога (Sprint 4).
type HomeItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Kind     string `json:"kind"`
	SourceID string `json:"sourceId,omitempty"`
	MediaID  string `json:"mediaItemId,omitempty"`
	Hash     string `json:"hash,omitempty"`
	FileID   int    `json:"fileId,omitempty"`
	// Playable — «карточку можно запустить сразу»: у раздачи известен файл.
	// Отдельный флаг, потому что fileIndex=0 у TorrServer значит «файл не выбран»,
	// и путать его с «первый файл» нельзя.
	Playable    bool    `json:"playable,omitempty"`
	URL         string  `json:"url,omitempty"`
	BrowserID   string  `json:"browserId,omitempty"`
	Path        string  `json:"path,omitempty"`
	Poster      string  `json:"poster,omitempty"`
	Year        int     `json:"year,omitempty"`
	Size        int64   `json:"size,omitempty"`
	Progress    float64 `json:"progress,omitempty"`
	PositionSec float64 `json:"positionSec,omitempty"`
	DurationSec float64 `json:"durationSec,omitempty"`
	Badge       string  `json:"badge,omitempty"`
}

// HomeStatus — почему на «Главной» пусто (и что с этим делать).
type HomeStatus struct {
	TorrServer string   `json:"torrserver"` // ok | degraded | down | unknown
	FileRoots  []string `json:"fileRoots"`
	Sources    int      `json:"sources"` // файлов в каталоге (media_source type=file)
	Catalog    bool     `json:"catalog"` // каталог TMDB (Sprint 4)
	Hints      []string `json:"hints,omitempty"`
}

// handleHome — GET /api/v1/home: «Продолжить», раздачи, недавние файлы.
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	resp := HomeResponse{Sections: []HomeSection{}}
	if s.d.Store == nil {
		s.writeError(w, r, errInternal(errNoStore))
		return
	}

	if items := s.homeContinue(ctx, 20); len(items) > 0 {
		resp.Sections = append(resp.Sections, HomeSection{ID: "continue", Title: "Продолжить", Items: items})
	}
	if items := s.homeTorrents(ctx, 20); len(items) > 0 {
		resp.Sections = append(resp.Sections, HomeSection{ID: "torrents", Title: "Раздачи", Items: items})
	}
	if items := s.homeFiles(ctx, 20); len(items) > 0 {
		resp.Sections = append(resp.Sections, HomeSection{ID: "files", Title: "Файлы на ПК", Items: items})
	}
	if items := s.homeOnline(ctx, 20); len(items) > 0 {
		resp.Sections = append(resp.Sections, HomeSection{ID: "online", Title: "Онлайн", Items: items})
	}

	resp.Status = s.homeStatus(ctx)
	writeJSON(w, http.StatusOK, resp)
}

// homeContinue — «Продолжить»: незакрытые сессии с позицией > 30 с.
func (s *Server) homeContinue(ctx context.Context, limit int) []HomeItem {
	items, err := s.d.Store.Playback.Continue(ctx, limit)
	if err != nil {
		return nil
	}
	out := make([]HomeItem, 0, len(items))
	for _, p := range items {
		out = append(out, s.homeItemFromPlayback(ctx, p))
	}
	return out
}

// homeItemFromPlayback превращает запись истории в карточку, по которой можно
// сразу продолжить просмотр: у файла — по mediaSourceId, у раздачи — по hash+fileId.
func (s *Server) homeItemFromPlayback(ctx context.Context, p store.Playback) HomeItem {
	item := HomeItem{
		ID: p.MediaItemID, MediaID: p.MediaItemID, Kind: "media",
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
//
// Экран не должен висеть из-за чужого процесса: если TorrServer завис (порт
// открыт, ответа нет), клиентский таймаут 20 с на ТВ выглядел бы как «Главная
// не грузится». Отказ в соединении приходит мгновенно, так что короткий срок
// ничего не ухудшает.
const homeProbeTimeout = 2500 * time.Millisecond

// homeTorrents — активные раздачи TorrServer.
func (s *Server) homeTorrents(ctx context.Context, limit int) []HomeItem {
	if s.d.Torrent == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, homeProbeTimeout)
	defer cancel()
	list, err := s.d.Torrent.List(ctx)
	if err != nil {
		// Мотор не отвечает — причина уйдёт в Status.Hints, полки не будет.
		return nil
	}
	out := make([]HomeItem, 0, len(list))
	for i, t := range list {
		if i >= limit {
			break
		}
		out = append(out, HomeItem{
			ID: t.Hash, Title: t.Title, Kind: "torrent", Hash: t.Hash,
			Progress: t.Progress,
			Badge:    formatPercent(t.Progress),
		})
	}
	return out
}

// homeFiles — недавние файлы из каталога (после скана; docs/06 §4).
func (s *Server) homeFiles(ctx context.Context, limit int) []HomeItem {
	sources, err := s.d.Store.Media.RecentSources(ctx, "file", limit)
	if err != nil {
		return nil
	}
	out := make([]HomeItem, 0, len(sources))
	for _, src := range sources {
		item := HomeItem{
			ID: src.MediaItemID, MediaID: src.MediaItemID, Kind: "file",
			SourceID: src.ID, Path: src.Path, Size: src.Size,
			Title: torrentTitle(src.Path),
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
	var out []HomeItem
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
				item := HomeItem{
					ID:       src.MediaItemID,
					MediaID:  src.MediaItemID,
					SourceID: src.ID,
					Kind:     "online",
					URL:      src.Path,
					Playable: true,
					Title:    src.Path,
					Badge:    "online",
				}
				if src.MediaItemID != "" {
					if m, merr := s.d.Store.Media.Item(ctx, src.MediaItemID); merr == nil && m.Title != "" {
						item.Title = m.Title
						item.DurationSec = float64(m.DurationSec)
					}
				}
				out = append(out, item)
			}
		}
	}
	return out
}

// homeStatus собирает причины пустоты. Это не «диагностика для разработчика»,
// а тексты, которые клиент показывает на ТВ, чтобы человек понимал, что делать.
func (s *Server) homeStatus(ctx context.Context) HomeStatus {
	st := HomeStatus{TorrServer: s.torrentState(ctx), FileRoots: []string{}}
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
