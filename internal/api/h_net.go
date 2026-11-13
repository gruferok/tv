package api

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	orcnet "orc/internal/net"
	"orc/internal/torrent"
)

// NetConnectionDTO — одна запись журнала сетевых решений (GET /api/v1/net/connections).
type NetConnectionDTO struct {
	ID       int64     `json:"id"`
	TS       time.Time `json:"ts"`
	ClientIP string    `json:"clientIp,omitempty"`
	Domain   string    `json:"domain,omitempty"`
	Dst      string    `json:"dst,omitempty"`
	Port     int       `json:"port,omitempty"`
	Protocol string    `json:"protocol,omitempty"`
	RuleID   string    `json:"ruleId,omitempty"`
	GroupID  string    `json:"groupId,omitempty"`
	Outbound string    `json:"outbound"`
	Bytes    int64     `json:"bytes,omitempty"`
}

// ActiveNetSessionDTO — активный поток/соединение внутри состояния orc.
type ActiveNetSessionDTO struct {
	Session  string `json:"session"`
	Kind     string `json:"kind"` // hls | file | torrent | online
	Mode     string `json:"mode"`
	State    string `json:"state"`
	SourceID string `json:"sourceId,omitempty"`
}

// NetConnectionsResponse — ответ GET /api/v1/net/connections.
type NetConnectionsResponse struct {
	Items  []NetConnectionDTO    `json:"items"`
	Active []ActiveNetSessionDTO `json:"active"`
	Total  int                   `json:"total"`
}

// handleNetForwarding — POST /api/v1/net/forwarding (P-20, docs/13, ADR-19).
// Любая попытка переключить системный IP-форвардинг отклоняется политикой проекта:
// изменение IPEnableRouter / NetIPInterface -Forwarding ломает VPN/прокси-клиент на ПК.
func (s *Server) handleNetForwarding(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, 4096)
		if _, err := io.Copy(io.Discard, limited); err != nil {
			s.writeError(w, r, errBadRequest("слишком большое или некорректное тело запроса"))
			return
		}
	}
	writeJSON(w, http.StatusNotImplemented, errorResponse{
		Error: errorBody{
			Code: CodeForwardingDisabled,
			Message: "Изменение системного IP-форвардинга отключено политикой проекта (docs/13): " +
				"проброс маршрутизации Windows ломает VPN/прокси на ПК. " +
				"Используйте режим delivery.mode=pc-proxy или правила внутри прокси-клиента.",
			Details: map[string]any{
				"doc":         "docs/13-proxy-routing-for-orc.md",
				"alternative": "delivery.mode=pc-proxy",
			},
		},
	})
}

// handleNetStatus — GET /api/v1/net/status (P-21, P-23, P-25).
func (s *Server) handleNetStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	torrState := "unknown"
	if s.d.Torrent != nil {
		switch err := s.d.Torrent.Health(ctx); {
		case err == nil:
			torrState = "ok"
		case errors.Is(err, torrent.ErrNotRunning):
			torrState = "down"
		default:
			torrState = "degraded"
		}
	}
	writeJSON(w, http.StatusOK, s.net.Status(ctx, torrState))
}

// handleNetWhoAmI — GET /api/v1/net/whoami (P-21).
func (s *Server) handleNetWhoAmI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.net.WhoAmI(r))
}

// handleNetCheck — POST /api/v1/net/check (P-21).
func (s *Server) handleNetCheck(w http.ResponseWriter, r *http.Request) {
	var req orcnet.CheckRequest
	if r.Body != nil && r.ContentLength != 0 {
		decErr := decodeBody(w, r, &req)
		if decErr != nil {
			// Пустое тело при неизвестном ContentLength (-1) допустимо: запускаем полный набор проверок.
			if !strings.Contains(decErr.Error(), "EOF") {
				s.writeError(w, r, decErr)
				return
			}
		}
	}
	resp, err := s.net.Check(r.Context(), req.Target)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleNetConnections — GET /api/v1/net/connections (P-21).
func (s *Server) handleNetConnections(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50, 1, 500)
	filter := strings.TrimSpace(r.URL.Query().Get("filter"))
	if filter == "" {
		filter = strings.TrimSpace(r.URL.Query().Get("outbound"))
	}
	switch filter {
	case "", "vpn", "proxy", "direct", "block":
	default:
		s.writeError(w, r, errBadRequest("неизвестный фильтр outbound: %q (ожидается vpn, proxy, direct или block)", filter))
		return
	}
	clientFilter := strings.TrimSpace(r.URL.Query().Get("client"))

	items := make([]NetConnectionDTO, 0)
	if s.d.Store != nil && s.d.Store.Net != nil {
		rows, err := s.d.Store.Net.Connections(r.Context(), limit, filter)
		if err != nil {
			s.writeError(w, r, errInternal(err))
			return
		}
		for _, it := range rows {
			if clientFilter != "" && it.ClientIP != clientFilter {
				continue
			}
			items = append(items, NetConnectionDTO{
				ID:       it.ID,
				TS:       it.TS,
				ClientIP: it.ClientIP,
				Domain:   it.Domain,
				Dst:      it.Dst,
				Port:     it.Port,
				Protocol: it.Protocol,
				RuleID:   it.RuleID,
				GroupID:  it.GroupID,
				Outbound: it.Outbound,
				Bytes:    it.Bytes,
			})
		}
	}
	active := make([]ActiveNetSessionDTO, 0)
	if s.d.Registry != nil {
		for _, sess := range s.d.Registry.List() {
			active = append(active, ActiveNetSessionDTO{
				Session:  sess.ID,
				Kind:     sess.SourceType,
				Mode:     sess.Mode,
				State:    sess.State,
				SourceID: sess.SourceID,
			})
		}
	}
	if s.browser != nil {
		for _, tab := range s.browser.List() {
			active = append(active, ActiveNetSessionDTO{
				Session:  tab.ID,
				Kind:     "browser",
				Mode:     tab.WindowMode,
				State:    tab.Extraction.State,
				SourceID: tab.URL,
			})
		}
	}
	writeJSON(w, http.StatusOK, NetConnectionsResponse{
		Items:  items,
		Active: active,
		Total:  len(items),
	})
}

// handleNetRulesGet — GET /api/v1/net/rules (P-22).
func (s *Server) handleNetRulesGet(w http.ResponseWriter, _ *http.Request) {
	rs, err := s.net.GetRules()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{
			Error: errorBody{Code: CodeInternal, Message: "не удалось прочитать файл правил маршрутизации"},
		})
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

// handleNetRulesPut — PUT /api/v1/net/rules (P-22).
func (s *Server) handleNetRulesPut(w http.ResponseWriter, r *http.Request) {
	var req orcnet.RulesSet
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	res, err := s.net.SaveRules(req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Store != nil && s.d.Store.Net != nil {
		_ = s.d.Store.Net.Event(r.Context(), "rules_updated", "правила маршрутизации обновлены", "")
	}
	writeJSON(w, http.StatusOK, res)
}

// handleNetRulesPresets — GET /api/v1/net/rules/presets (P-22).
func (s *Server) handleNetRulesPresets(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.net.Presets())
}
