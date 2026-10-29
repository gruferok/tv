package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/torrent"
)

// Коды ошибок из docs/08 §1.2. Клиент различает их и показывает человеку разный текст.
const (
	CodeBadRequest      = "BAD_REQUEST"
	CodeAuthFailed      = "AUTH_FAILED"
	CodeNotFound        = "NOT_FOUND"
	CodeConflict        = "CONFLICT"
	CodeTVUnsupported   = "TV_UNSUPPORTED_CODEC"
	CodeBitrateTooHigh  = "BITRATE_TOO_HIGH"
	CodeSourceNotReady  = "SOURCE_NOT_READY"
	CodeTorrentNoPieces = "TORRENT_NO_PIECES"
	CodeInternal        = "INTERNAL"
	CodeNetRuleBlocked  = "NET_RULE_BLOCKED"
	CodeUpstreamDown    = "UPSTREAM_DOWN"
	CodeNotImplemented  = "NOT_IMPLEMENTED"
)

// apiError — ошибка с кодом и HTTP-статусом.
type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
	// cause — техническая причина ТОЛЬКО для журнала ПК: в теле ответа её нет
	// (сырой текст ошибки содержит пути и адреса) — rev/consensus.md F28.
	cause error
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func errBadRequest(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest,
		Message: fmt.Sprintf(format, args...)}
}

func errNotFound(what string) *apiError {
	return &apiError{Status: http.StatusNotFound, Code: CodeNotFound, Message: what + " не найдено"}
}

// errInternal — 500 для человека, а не для разработчика.
//
// Message — одна понятная фраза, техническая причина (err) живёт ТОЛЬКО в
// журнале ПК (пишется в writeError через apiError.cause): сырой текст ошибки
// содержит пути и адреса и не должен уезжать на ТВ в details (docs/08 §1.2,
// rev/consensus.md F28).
func errInternal(err error) *apiError {
	msg := "внутренняя ошибка orc — подробности в журнале на ПК"
	return &apiError{Status: http.StatusInternalServerError, Code: CodeInternal, Message: msg, cause: err}
}

func errNotImplemented(what string) *apiError {
	return &apiError{Status: http.StatusNotImplemented, Code: CodeNotImplemented,
		Message: "ещё не реализовано: " + what,
		Details: map[string]any{"hint": "эндпоинт появится в соответствующем спринте (см. docs/03)"}}
}

// errorResponse — тело ответа об ошибке (единый формат, docs/08 §1.2).
type errorResponse struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// writeJSON отдаёт JSON-ответ с нужным статусом.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// API не должно кэшироваться: токен и состояние меняются (docs/08 §1.3).
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// writeError превращает ошибку в ответ по таблице кодов docs/08 §1.2.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	ae := classify(err)
	if ae.Status >= 500 {
		s.bumpErrors()
		if s.d.Log != nil {
			// Техническая причина — в журнал, наружу не отдаётся (F28).
			cause := err.Error()
			var typed *apiError
			if errors.As(err, &typed) && typed.cause != nil {
				cause = typed.cause.Error()
			}
			s.d.Log.Error("ошибка обработчика", "path", r.URL.Path, "code", ae.Code, "err", cause)
		}
	}
	writeJSON(w, ae.Status, errorResponse{Error: errorBody{Code: ae.Code, Message: ae.Message, Details: ae.Details}})
}

// classify сопоставляет внутренние ошибки с кодами контракта.
func classify(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, torrent.ErrNotFound):
		return &apiError{Status: http.StatusNotFound, Code: CodeNotFound, Message: err.Error()}
	case errors.Is(err, torrent.ErrNotRunning):
		// 503 + UPSTREAM_DOWN: это не ошибка приложения на ТВ, а «на ПК не запущен
		// TorrServer». Клиент по коду покажет подсказку, а не «INTERNAL» (docs/08 §1.2).
		return &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "TorrServer не запущен на ПК — раздачи и торрент-потоки недоступны",
			Details: map[string]any{
				"hint":   "запустите службу torrserver на ПК: Get-Service torrserver | Start-Service",
				"reason": err.Error(),
			}}
	case errors.Is(err, fsmedia.ErrNoRoots):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest,
			Message: "не заданы папки с фильмами (files.roots)",
			Details: map[string]any{
				"hint": "укажите папки в веб-морде (блок «Файлы») или в config\\orc.config.json → files.roots",
			}}
	case errors.Is(err, torrent.ErrNotReady), errors.Is(err, hls.ErrSegmentNotReady):
		return &apiError{Status: http.StatusFailedDependency, Code: CodeSourceNotReady, Message: err.Error()}
	case errors.Is(err, playback.ErrUnsupported):
		return &apiError{Status: http.StatusConflict, Code: CodeTVUnsupported, Message: err.Error()}
	case errors.Is(err, fsmedia.ErrOutsideRoots):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: err.Error()}
	case errors.Is(err, context.DeadlineExceeded):
		return &apiError{Status: http.StatusFailedDependency, Code: CodeSourceNotReady, Message: "источник не успел подготовиться"}
	default:
		return errInternal(err)
	}
}

// decodeBody читает JSON-тело запроса (с ограничением размера: ТВ не должен присылать мегабайты).
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	if r.Body == nil {
		return errBadRequest("пустое тело запроса")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errBadRequest("некорректный JSON: %v", err)
	}
	return nil
}

// notImplemented возвращает обработчик-заглушку с честным кодом NOT_IMPLEMENTED.
func (s *Server) notImplemented(what string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, errNotImplemented(what))
	}
}

// queryInt читает целочисленный параметр с дефолтом и границами (пагинация, limit).
func queryInt(r *http.Request, name string, def, min, max int) int {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return def
	}
	n, err := parsePositiveInt(v)
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	if max > 0 && n > max {
		return max
	}
	return n
}

func parsePositiveInt(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, errors.New("пусто")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errors.New("не число")
		}
		// Потолка в 1 000 000 больше нет: `since` (курсор long-poll) растёт со
		// временем и уходил за лимит, после чего queryInt молча возвращал 0 и
		// панель повторно доставляла уже исполненные команды (rev/3.md №20,
		// rev/consensus.md F28). Ограничение — только переполнение; именованные
		// параметры (tail/limit) по-прежнему зажимаются max в queryInt.
		if n > (1<<62)/10 {
			return 0, errors.New("слишком большое")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}
