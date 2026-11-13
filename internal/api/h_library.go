package api

import (
	"net/http"
	"time"
)

// LibraryItem — элемент «Продолжить»/«История» для клиента.
type LibraryItem struct {
	MediaID     string         `json:"mediaItemId"`
	SourceID    string         `json:"mediaSourceId,omitempty"`
	Source      *HomeSourceDTO `json:"source,omitempty"`
	Poster      string         `json:"poster,omitempty"`
	Session     string         `json:"session,omitempty"`
	Mode        string         `json:"mode,omitempty"`
	PositionSec float64        `json:"positionSec"`
	DurationSec float64        `json:"durationSec,omitempty"`
	Progress    float64        `json:"progress,omitempty"`
	Title       string         `json:"title,omitempty"`
	StartedAt   time.Time      `json:"startedAt"`
	/* Указатель: у открытой сессии endedAt нет вовсе. С time.Time omitempty
	   не работает — клиент видел «0001-01-01T00:00:00Z» и считал запись
	   закрытой (ревью 2026-10-29, C17). */
	EndedAt *time.Time `json:"endedAt,omitempty"`
}

// handleContinue — GET /api/v1/continue: «Продолжить просмотр» (незакрытые позиции > 30 с).
func (s *Server) handleContinue(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 20, 1, 100)
	items, err := s.d.Store.Playback.Continue(r.Context(), limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]LibraryItem, 0, len(items))
	for _, p := range items {
		out = append(out, s.libraryItem(r, p.MediaItemID, p.MediaSourceID, p.Session, p.Mode,
			p.PositionSec, p.DurationSec, p.StartedAt, p.EndedAt))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// handleHistory — GET /api/v1/history: что и когда смотрели.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50, 1, 200)
	items, err := s.d.Store.Playback.History(r.Context(), limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]LibraryItem, 0, len(items))
	for _, p := range items {
		out = append(out, s.libraryItem(r, p.MediaItemID, p.MediaSourceID, p.Session, p.Mode,
			p.PositionSec, p.DurationSec, p.StartedAt, p.EndedAt))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// libraryItem дотягивает заголовок из каталога (если запись ещё в БД) и считает прогресс.
func (s *Server) libraryItem(r *http.Request, mediaID, sourceID, session, mode string, pos, dur float64,
	started time.Time, ended *time.Time) LibraryItem {
	item := LibraryItem{
		MediaID: mediaID, SourceID: sourceID, Session: session, Mode: mode,
		PositionSec: pos, DurationSec: dur, StartedAt: started, EndedAt: ended,
	}
	if dur > 0 {
		item.Progress = pos / dur
	}
	if mediaID != "" {
		if m, err := s.d.Store.Media.Item(r.Context(), mediaID); err == nil {
			item.Title = m.Title
			item.Poster = m.PosterLocal
			if item.DurationSec == 0 {
				item.DurationSec = float64(m.DurationSec)
			}
		}
	}
	if sourceID != "" {
		if src, err := s.d.Store.Media.Source(r.Context(), sourceID); err == nil {
			item.Source = homeSourceFromMediaSource(src)
			if item.Title == "" {
				item.Title = torrentTitle(src.Path)
			}
		}
	}
	return item
}
