package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"orc/internal/browser"
	orcnet "orc/internal/net"
)

// BrowserTabDTO — представление вкладки фонового браузера в API (docs/08 §13, docs/14 P-14).
type BrowserTabDTO struct {
	ID          string                  `json:"id"`
	BrowserID   string                  `json:"browserId"`
	State       string                  `json:"state"`
	URL         string                  `json:"url"`
	Title       string                  `json:"title"`
	DurationSec float64                 `json:"durationSec,omitempty"`
	WindowMode  string                  `json:"windowMode"`
	Extraction  browser.Extraction      `json:"extraction"`
	Extensions  []browser.ExtensionInfo `json:"extensions"`
	Warnings    []string                `json:"warnings,omitempty"`
}

func toBrowserTabDTO(snap browser.TabSnapshot) BrowserTabDTO {
	exts := snap.Extensions
	if exts == nil {
		exts = []browser.ExtensionInfo{}
	}
	if snap.Extraction.Candidates == nil {
		snap.Extraction.Candidates = []browser.StreamCandidate{}
	}
	return BrowserTabDTO{
		ID:          snap.ID,
		BrowserID:   snap.ID,
		State:       snap.Extraction.State,
		URL:         snap.URL,
		Title:       snap.Title,
		DurationSec: snap.DurationSec,
		WindowMode:  snap.WindowMode,
		Extraction:  snap.Extraction,
		Extensions:  exts,
		Warnings:    snap.Warnings,
	}
}

func validBrowserID(id string) bool {
	if len(id) < 3 || len(id) > 32 || !strings.HasPrefix(id, "b_") {
		return false
	}
	for _, r := range id[2:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *Server) isKillSwitchTripped() bool {
	if s == nil || s.net == nil {
		return false
	}
	return s.net.KillSwitch().Status().State == orcnet.KillSwitchTripped
}

func errKillSwitchBlocked() *apiError {
	return &apiError{
		Status:  http.StatusServiceUnavailable,
		Code:    CodeNetRuleBlocked,
		Message: "внутренний kill-switch активен — открытие внешних онлайн-источников заблокировано",
	}
}

// handleBrowserOpen — POST /api/v1/browser/open {url} → {id, browserId, state, extraction, ...}.
func (s *Server) handleBrowserOpen(w http.ResponseWriter, r *http.Request) {
	if s.isKillSwitchTripped() {
		s.writeError(w, r, errKillSwitchBlocked())
		return
	}
	var req BrowserOpenRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	snap, err := s.browser.Open(r.Context(), req.URL)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toBrowserTabDTO(snap))
}

// handleBrowserGet — GET /api/v1/browser/{id}.
// Специальный id="list" возвращает список всех открытых вкладок для экрана «Онлайн».
func (s *Server) handleBrowserGet(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "list" {
		snaps := s.browser.List()
		items := make([]BrowserTabDTO, 0, len(snaps))
		for _, sn := range snaps {
			items = append(items, toBrowserTabDTO(sn))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	if !validBrowserID(id) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", id))
		return
	}
	snap, err := s.browser.Get(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toBrowserTabDTO(snap))
}

// handleBrowserClose — DELETE /api/v1/browser/{id} → 204.
func (s *Server) handleBrowserClose(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validBrowserID(id) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", id))
		return
	}
	if err := s.browser.Close(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleBrowserInput — POST /api/v1/browser/{id}/input → 204.
func (s *Server) handleBrowserInput(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validBrowserID(id) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", id))
		return
	}
	var req browser.InputRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := s.browser.SendInput(r.Context(), id, req); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleBrowserWindow — POST /api/v1/browser/{id}/window {mode:"show"|"hide"} → 204.
func (s *Server) handleBrowserWindow(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validBrowserID(id) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", id))
		return
	}
	var req browser.WindowRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := s.browser.SetWindowMode(r.Context(), id, req); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleBrowserReloadExtensions — POST /api/v1/browser/{id}/reload-extensions → {loaded, failed, warnings}.
func (s *Server) handleBrowserReloadExtensions(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	targetTab := ""
	if id != "all" && id != "_" {
		if !validBrowserID(id) {
			s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", id))
			return
		}
		targetTab = id
	}
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, 64<<10)
		raw, err := io.ReadAll(limited)
		if err != nil {
			s.writeError(w, r, errBadRequest("слишком большое тело запроса"))
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var empty struct{}
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if derr := dec.Decode(&empty); derr != nil && !errors.Is(derr, io.EOF) {
				s.writeError(w, r, errBadRequest("некорректный JSON: %v", derr))
				return
			}
		}
	}
	rep, err := s.browser.ReloadExtensions(r.Context(), targetTab)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
