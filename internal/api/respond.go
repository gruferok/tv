package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"orc/internal/browser"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	orcnet "orc/internal/net"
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
	// CodeSessionRunning / CodeTooManyStreams: одна сессия — один ffmpeg, и не
	// больше ffmpeg.maxConcurrent одновременно (ревью 2026-10-29, C06).
	CodeSessionRunning = "SESSION_RUNNING"
	CodeTooManyStreams = "TOO_MANY_STREAMS"
	// CodeForwardingDisabled — ответ 501 на попытку переключить системный форвардинг ОС (docs/13).
	CodeForwardingDisabled = "FORWARDING_DISABLED_BY_POLICY"
	// CodeValidationError — ошибка проверки правил маршрутизации (PUT /api/v1/net/rules).
	CodeValidationError = "VALIDATION_ERROR"
	// CodeDRMProtected — онлайн-источник защищён DRM (docs/08 §13).
	CodeDRMProtected = "DRM_PROTECTED"
)

// apiError — ошибка с кодом и HTTP-статусом.
type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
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
// Раньше в Message уходил сырой текст ошибки, и на ТВ появлялось, например,
// «dial tcp 127.0.0.1:8090: connectex: No connection could be made…» с кодом
// INTERNAL. Теперь Message — одна понятная фраза, а техническая причина живёт
// в details.reason и в журнале ПК (docs/08 §1.2: клиент показывает message).
func errInternal(err error) *apiError {
	msg := "внутренняя ошибка orc — подробности в журнале на ПК"
	ae := &apiError{Status: http.StatusInternalServerError, Code: CodeInternal, Message: msg}
	if err != nil {
		ae.Details = map[string]any{"reason": err.Error()}
	}
	return ae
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
			s.d.Log.Error("ошибка обработчика", "path", r.URL.Path, "code", ae.Code, "err", err.Error())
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
	case errors.Is(err, store.ErrNotFound), errors.Is(err, torrent.ErrNotFound), errors.Is(err, playback.ErrFileNotFound), errors.Is(err, browser.ErrNotFound):
		return &apiError{Status: http.StatusNotFound, Code: CodeNotFound, Message: err.Error()}
	case errors.Is(err, torrent.ErrInvalidMagnet), errors.Is(err, browser.ErrBadInput):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: err.Error()}
	case errors.Is(err, browser.ErrMaxTabsReached):
		return &apiError{Status: http.StatusConflict, Code: CodeConflict, Message: err.Error()}
	case errors.Is(err, browser.ErrDRMProtected):
		return &apiError{
			Status:  http.StatusConflict,
			Code:    CodeDRMProtected,
			Message: "сервис защищён DRM, используйте приложение ТВ",
			Details: map[string]any{"reason": err.Error()},
		}
	case errors.Is(err, browser.ErrSourceNotReady):
		return &apiError{Status: http.StatusFailedDependency, Code: CodeSourceNotReady, Message: err.Error()}
	case errors.Is(err, browser.ErrNoBrowser), errors.Is(err, browser.ErrBrowserDown):
		return &apiError{
			Status:  http.StatusServiceUnavailable,
			Code:    CodeUpstreamDown,
			Message: "фоновый браузер Chrome/Edge не запущен или не найден на ПК — онлайн-источники недоступны",
			Details: map[string]any{
				"hint":   "установите Chrome/Edge на ПК либо укажите путь в config\\orc.config.json → browser.binary (см. docs/12 §7)",
				"reason": err.Error(),
			},
		}
	case errors.Is(err, torrent.ErrNotRunning):
		// 503 + UPSTREAM_DOWN: это не ошибка приложения на ТВ, а «на ПК не запущен
		// TorrServer». Клиент по коду покажет подсказку, а не «INTERNAL» (docs/08 §1.2).
		return &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "TorrServer не запущен на ПК — раздачи и торрент-потоки недоступны",
			Details: map[string]any{
				"hint":   "запустите задачу torrserver на ПК: Start-ScheduledTask -TaskName torrserver",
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
	case errors.Is(err, hls.ErrSessionRunning):
		return &apiError{Status: http.StatusConflict, Code: CodeSessionRunning,
			Message: "поток этой сессии уже готовится — дождитесь старта или остановите сессию"}
	case errors.Is(err, hls.ErrTooManyStreams):
		return &apiError{Status: http.StatusServiceUnavailable, Code: CodeTooManyStreams,
			Message: "на ПК уже идёт максимальное число потоков — остановите лишнее воспроизведение",
			Details: map[string]any{"hint": "лимит задаётся в config\\orc.config.json → ffmpeg.maxConcurrent"}}
	case errors.Is(err, playback.ErrUnsupported):
		return &apiError{Status: http.StatusConflict, Code: CodeTVUnsupported, Message: err.Error()}
	case errors.Is(err, hls.ErrInvalidFileName):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: err.Error()}
	case errors.Is(err, hls.ErrPlaylistTooLarge), errors.Is(err, torrent.ErrResponseTooLarge):
		return &apiError{Status: http.StatusBadGateway, Code: CodeUpstreamDown, Message: err.Error()}
	case errors.Is(err, fsmedia.ErrOutsideRoots):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: err.Error()}
	case errors.Is(err, orcnet.ErrInvalidTarget):
		return &apiError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: err.Error()}
	case errors.Is(err, orcnet.ErrRulesValidation):
		return &apiError{Status: http.StatusBadRequest, Code: CodeValidationError, Message: err.Error()}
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

// queryInt64 — как queryInt, но для 64-битных курсоров (since в /tv/commands).
// Отличие принципиальное: молча вернуть значение по умолчанию нельзя. Раньше
// `since` шёл через queryInt с потолком 1 000 000, и `since=1000001` превращался
// в 0 — сервер отдавал последние команды, приложение применяло их повторно
// (ревью 2026-10-29, C12). Здесь мусор и отрицательные значения — ошибка 400.
func queryInt64(r *http.Request, name string) (int64, bool, error) {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false, errBadRequest("параметр %s должен быть целым числом (получено %q)", name, v)
	}
	if n < 0 {
		return 0, false, errBadRequest("параметр %s не может быть отрицательным", name)
	}
	return n, true, nil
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
		n = n*10 + int(r-'0')
		if n > 1_000_000 {
			return 0, errors.New("слишком большое")
		}
	}
	return n, nil
}
