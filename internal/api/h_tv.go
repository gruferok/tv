package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"orc/internal/tvctl"
	"orc/internal/tvlink"
)

// Обработчики раздела 12 docs/08 — управление ТВ: панель ↔ приложение (ADR-14).
//
// Поверхности:
//   - приложение на ТВ: GET /api/v1/tv/commands?since= (long-poll) и POST /api/v1/tv/state;
//   - веб-панель на ПК: POST /api/v1/tv/commands, GET /api/v1/tv/state, /tv/remote/*, /tv/power, /tv/info.
//
// Команды уровня ТВ (звук, питание, запуск приложений) идут через internal/tvctl —
// это WS-remote самого телевизора, а не наше приложение.

// handleTVStateGet — GET /api/v1/tv/state: зеркало ТВ для панели.
//
// Ответ — состояние, присланное приложением, plus возраст данных: панель должна
// отличать «ТВ играет» от «ТВ молчит» (stale), иначе зеркало врёт.
func (s *Server) handleTVStateGet(w http.ResponseWriter, r *http.Request) {
	if s.d.Link == nil {
		s.writeError(w, r, errInternal(errNoTVLink))
		return
	}
	state, has, stale := s.d.Link.State()
	last := s.d.Link.LastStateAt()
	resp := TVStateResponse{
		Has:     has,
		Stale:   stale,
		AgeMs:   ageMs(last),
		State:   state,
		Updated: last,
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleTVStatePost — POST /api/v1/tv/state: приложение публикует состояние (троттлинг 1 Гц).
func (s *Server) handleTVStatePost(w http.ResponseWriter, r *http.Request) {
	if s.d.Link == nil {
		s.writeError(w, r, errInternal(errNoTVLink))
		return
	}
	var state tvlink.State
	if err := decodeBody(w, r, &state); err != nil {
		s.writeError(w, r, err)
		return
	}
	saved := s.d.Link.SetState(state)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updatedAt": saved.UpdatedAt})
}

// handleTVCommandsPoll — GET /api/v1/tv/commands?since=<seq>: long-poll для приложения.
//
// Держим соединение до tvlink.longPollSec, но отдаём команду сразу после появления:
// бюджет «клик в панели → реакция на ТВ» — 300 мс (docs/08 §12).
func (s *Server) handleTVCommandsPoll(w http.ResponseWriter, r *http.Request) {
	if s.d.Link == nil {
		s.writeError(w, r, errInternal(errNoTVLink))
		return
	}
	since, sinceErr := parseSince(r)
	if sinceErr != nil {
		s.writeError(w, r, sinceErr)
		return
	}
	wait := time.Duration(s.d.Cfg.TVLink.LongPollSec) * time.Second
	if wait <= 0 {
		wait = 30 * time.Second
	}
	// Таймаут записи снимаем: ответ может уйти через десятки секунд.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	cmds, err := s.d.Link.Wait(r.Context(), since, wait)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return // клиент отключился — это не ошибка сервера
		}
		s.writeError(w, r, errInternal(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commands": cmds, "seq": lastSeq(cmds)})
}

// handleTVCommandsPost — POST /api/v1/tv/commands: панель (или телефон) шлёт команду.
func (s *Server) handleTVCommandsPost(w http.ResponseWriter, r *http.Request) {
	if s.d.Link == nil {
		s.writeError(w, r, errInternal(errNoTVLink))
		return
	}
	var req struct {
		Key    string         `json:"key"`
		Action string         `json:"action"`
		Args   map[string]any `json:"args"`
		Text   string         `json:"text"`
		HoldMs int            `json:"holdMs"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	cmd, err := s.pushTVCommand(req.Key, req.Action, req.Text, req.Args, req.HoldMs)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"seq": cmd.Seq})
}

// pushTVCommand раскладывает запрос панели на три класса команд (одно ядро, docs/12 §5.2).
func (s *Server) pushTVCommand(key, action, text string, args map[string]any, holdMs int) (tvlink.Command, error) {
	switch {
	case text != "":
		return s.d.Link.PushText(text)
	case key != "" && action != "":
		return tvlink.Command{}, errBadRequest("указывайте либо key (клавиша), либо action (действие), не оба")
	case key != "":
		cmd, err := s.d.Link.PushKey(key, holdMs)
		if err != nil {
			return tvlink.Command{}, errBadRequest("%v", err)
		}
		return cmd, nil
	case action != "":
		cmd, err := s.d.Link.PushAction(action, args)
		if err != nil {
			return tvlink.Command{}, errBadRequest("%v", err)
		}
		return cmd, nil
	default:
		return tvlink.Command{}, errBadRequest("команда пустая: нужен key, action или text")
	}
}

// handleTVRemoteKey — POST /api/v1/tv/remote/key: ключ уровня ТВ (WS-remote).
func (s *Server) handleTVRemoteKey(w http.ResponseWriter, r *http.Request) {
	if s.d.TVCtl == nil {
		s.writeError(w, r, errNotImplemented("управление ТВ (Sprint 8)"))
		return
	}
	var req struct {
		Key   string `json:"key"`
		Times int    `json:"times"`
		Hold  bool   `json:"hold"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if req.Key == "" {
		s.writeError(w, r, errBadRequest("не указан ключ ТВ (например KEY_VOLUP)"))
		return
	}
	if req.Times < 0 || req.Times > maxKeyRepeat {
		s.writeError(w, r, errBadRequest("times: от 0 до %d (ТВ теряет команды при флуде)", maxKeyRepeat))
		return
	}
	hold := time.Duration(0)
	if req.Hold {
		hold = 700 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.d.TVCtl.Key(ctx, req.Key, req.Times, hold); err != nil {
		s.writeTVUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTVRemoteApp — POST /api/v1/tv/remote/app: запустить приложение ТВ по appId.
func (s *Server) handleTVRemoteApp(w http.ResponseWriter, r *http.Request) {
	if s.d.TVCtl == nil {
		s.writeError(w, r, errNotImplemented("управление ТВ (Sprint 8)"))
		return
	}
	var req struct {
		AppID string `json:"appId"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.d.TVCtl.LaunchApp(ctx, req.AppID); err != nil {
		s.writeTVUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTVRemoteBrowser — POST /api/v1/tv/remote/browser: открыть URL в браузере ТВ.
func (s *Server) handleTVRemoteBrowser(w http.ResponseWriter, r *http.Request) {
	if s.d.TVCtl == nil {
		s.writeError(w, r, errNotImplemented("управление ТВ (Sprint 8)"))
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := checkBrowserURL(req.URL); err != nil {
		s.writeError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.d.TVCtl.OpenURL(ctx, req.URL); err != nil {
		s.writeTVUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTVPower — POST /api/v1/tv/power: включить (WOL) или выключить (KEY_POWER).
func (s *Server) handleTVPower(w http.ResponseWriter, r *http.Request) {
	if s.d.TVCtl == nil {
		s.writeError(w, r, errNotImplemented("управление ТВ (Sprint 8)"))
		return
	}
	var req struct {
		State string `json:"state"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	switch req.State {
	case "on":
		if err := s.d.TVCtl.Wake(ctx); err != nil {
			s.writeTVUnavailable(w, r, err)
			return
		}
	case "off":
		if err := s.d.TVCtl.Key(ctx, "KEY_POWER", 1, 0); err != nil {
			s.writeTVUnavailable(w, r, err)
			return
		}
	default:
		s.writeError(w, r, errBadRequest("state: ожидается on или off"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTVInfo — GET /api/v1/tv/info: device-info ТВ (диагностика).
func (s *Server) handleTVInfo(w http.ResponseWriter, r *http.Request) {
	if s.d.TVCtl == nil {
		s.writeError(w, r, errNotImplemented("управление ТВ (Sprint 8)"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	info, err := s.d.TVCtl.Info(ctx)
	if err != nil {
		s.writeTVUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// writeTVUnavailable — ТВ не настроен или не ответил: честный 503, а не 500.
//
// Ошибка ввода (пустой appId, не заполненный tv.mac) — это 400: иначе панель
// напишет «ТВ не ответил», хотя ТВ тут не при чём, и пользователь пойдёт искать
// проблему не там.
func (s *Server) writeTVUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, tvctl.ErrBadInput) {
		s.writeError(w, r, errBadRequest("%v", err))
		return
	}
	if errors.Is(err, tvctl.ErrNotConfigured) {
		s.writeError(w, r, &apiError{
			Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "ТВ не описан в конфиге: укажите tv.ip (config/orc.config.json)",
			Details: map[string]any{"hint": "docs/12 §5.6 — адрес ТВ, порт WS-remote и MAC для WOL"},
		})
		return
	}
	s.writeError(w, r, &apiError{
		Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
		Message: "ТВ не ответил: " + err.Error(),
		Details: map[string]any{"hint": "проверьте, что ТВ включён, IP верный и Remote Control разрешён (T-25)"},
	})
}

// lastSeq — последний seq в пачке (приложение запомнит его как since).
func lastSeq(cmds []tvlink.Command) int64 {
	var last int64
	for _, c := range cmds {
		if c.Seq > last {
			last = c.Seq
		}
	}
	return last
}

// ageMs — возраст последнего состояния в миллисекундах (0, если состояния не было).
func ageMs(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	ms := time.Since(t).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return ms
}

// maxKeyRepeat — верхняя граница повторов одной клавиши за запрос.
const maxKeyRepeat = 20

// parseSince разбирает ?since=<seq>. Неверное значение — 400, а не молчаливый
// сброс в 0: иначе ТВ получит повтор всех ещё живых команд (ревью 8, S9).
func parseSince(r *http.Request) (int64, *apiError) {
	raw := strings.TrimSpace(r.URL.Query().Get("since"))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, errBadRequest("since: ожидается неотрицательное целое число")
	}
	return n, nil
}

// checkBrowserURL пропускает в браузер ТВ только http/https с хостом.
// Иначе через панель открываются file:, javascript: и прочие схемы (ревью 8, S9).
func checkBrowserURL(raw string) *apiError {
	if raw == "" {
		return errBadRequest("не указан url")
	}
	if len(raw) > 2048 {
		return errBadRequest("url длиннее 2048 символов")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errBadRequest("url не разобран")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errBadRequest("разрешены только http и https")
	}
	if u.Host == "" {
		return errBadRequest("в url нет хоста")
	}
	return nil
}
