package api

import (
	"errors"
	"net/http"
	"strings"

	"orc/internal/catalog"
	"orc/internal/store"
)

// handleCatalog обслуживает оба варианта маршрута GET /api/v1/catalog/{kind} (docs/08 §3):
//   - GET /api/v1/catalog/movie|tv?page=1&genre=… — страница категории (белый список разделов);
//   - GET /api/v1/catalog/{id} (m_…, tmdb_…, src_…) — полная карточка фильма/сериала с источниками.
func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if s.catalog == nil {
		s.writeError(w, r, &apiError{
			Status:  http.StatusServiceUnavailable,
			Code:    CodeUpstreamDown,
			Message: "каталог не инициализирован",
		})
		return
	}
	target := strings.TrimSpace(r.PathValue("kind"))
	if target == "" {
		s.writeError(w, r, errBadRequest("не указан раздел или идентификатор карточки"))
		return
	}

	lower := strings.ToLower(target)
	if lower == "movie" || lower == "tv" {
		page := queryInt(r, "page", 1, 1, 1000)
		perPage := queryInt(r, "limit", 20, 1, 50)
		genre := strings.TrimSpace(r.URL.Query().Get("genre"))
		res, err := s.catalog.ListCategory(r.Context(), lower, genre, page, perPage)
		if err != nil {
			if errors.Is(err, catalog.ErrBadKind) {
				s.writeError(w, r, errBadRequest("%v", err))
				return
			}
			s.writeError(w, r, errInternal(err))
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	if isCatalogCardID(target) {
		detail, err := s.catalog.GetCard(r.Context(), target)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				s.writeError(w, r, errNotFound("карточка "+target))
				return
			}
			s.writeError(w, r, errInternal(err))
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}

	s.writeError(w, r, errBadRequest("%v: %s", catalog.ErrBadKind, target))
}

// handleSearch — GET /api/v1/search?q=…&scope=all|tmdb|tv|torrents|files&page=1 (docs/08 §3).
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if s.catalog == nil {
		s.writeError(w, r, &apiError{
			Status:  http.StatusServiceUnavailable,
			Code:    CodeUpstreamDown,
			Message: "поиск не инициализирован",
		})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	page := queryInt(r, "page", 1, 1, 1000)
	perPage := queryInt(r, "limit", 20, 1, 50)

	res, err := s.catalog.Search(r.Context(), q, scope, page, perPage)
	if err != nil {
		if errors.Is(err, catalog.ErrBadScope) {
			s.writeError(w, r, errBadRequest("%v", err))
			return
		}
		s.writeError(w, r, errInternal(err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func isCatalogCardID(id string) bool {
	return strings.HasPrefix(id, "m_") ||
		strings.HasPrefix(id, "tmdb_") ||
		strings.HasPrefix(id, "src_")
}
