package api

import (
	"context"
	"errors"
	"net/http"
	neturl "net/url"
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
	since, sinceErr := parseSince(r.URL.Query().Get("since"))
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
	// epoch — метка жизни очереди: при смене счётчик seq начался заново, и
	// приложение обязано вести отсчёт с нуля, а не ждать номера больше старого
	// (иначе после перезапуска orc панель «не управляет ТВ», находка 34).
	writeJSON(w, http.StatusOK, map[string]any{
		"commands": cmds, "seq": lastSeq(cmds), "epoch": s.d.Link.Epoch(),
	})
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
	times, err := remoteKeyTimes(req.Times)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	hold := time.Duration(0)
	if req.Hold {
		hold = 700 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.d.TVCtl.Key(ctx, req.Key, times, hold); err != nil {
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
	url, err := remoteBrowserURL(req.URL)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.d.TVCtl.OpenURL(ctx, url); err != nil {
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

/*
sinceMax — предел номера команды, который имеет смысл принимать.

	Seq живёт в памяти (см. находку 34 про epoch) и не дотягивает до миллиона,
	а parsePositiveInt всё равно отказывает выше 1e6.
*/
const sinceMax = 1_000_000

/*
parseSince — строгий разбор ?since=.

	Было: queryInt(r, "since", 0, 0, 0) — при любом мусоре и при значении больше
	потолка тихо возвращался 0. Приложение на ТВ, прислав `since=abc`, получало
	ВСЮ очередь команд заново (включая уже выполненные «включить», «стоп»,
	«громкость») и повторяло их: панель жала одно, а телевизор мигал серией
	прошлых действий. Теперь мусор и перебор — 400, то есть клиент видит проблему
	и не выполняет команды второй раз. Пустое значение — законные «с начала».
*/
func parseSince(raw string) (int64, *apiError) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, nil
	}
	n, err := parsePositiveInt(v)
	if err != nil || n > sinceMax {
		return 0, errBadRequest("since: ожидается целое число от 0 до %d", sinceMax)
	}
	return int64(n), nil
}

/*
remoteKeyTimesMax — предел повторов одного нажатия.

	Было: times из тела уходил в TVCtl.Key без ограничения, и запрос с
	times=1000000 держал WS-канал ТВ и моргал интерфейсом минуты. Дольше
	двадцати повторов — это уже не «клик», а залипание.
*/
const remoteKeyTimesMax = 20

/*
remoteKeyTimes — нормализует число повторов: 0 и меньше — одно нажатие,

	больше потолка — ошибка, а не тихий кламп (панель должна знать, что просят
	невозможное).
*/
func remoteKeyTimes(n int) (int, *apiError) {
	if n < 0 {
		return 0, errBadRequest("times: отрицательное число повторов")
	}
	if n == 0 {
		return 1, nil
	}
	if n > remoteKeyTimesMax {
		return 0, errBadRequest("times: не больше %d повторов за запрос", remoteKeyTimesMax)
	}
	return n, nil
}

/*
remoteBrowserURL — allowlist схем для «открыть URL в браузере ТВ».

	Было: принимался любой непустой url, включая file:///mnt/…, javascript: и
	data:. Браузер ТВ открывал это на большом экране, то есть через панель можно
	было показать локальный файл и выполнить скрипт в контексте страницы.
	Разрешены только http и https с непустым хостом; логин/пароль в URL
	отклоняем — он попал бы в журнал и на экран телевизора.
*/
func remoteBrowserURL(raw string) (string, *apiError) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", errBadRequest("не указан url")
	}
	u, err := neturl.Parse(v)
	if err != nil {
		return "", errBadRequest("url: не разбирается как адрес")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errBadRequest("url: разрешены только http и https")
	}
	if u.Host == "" {
		return "", errBadRequest("url: не указан хост")
	}
	if u.User != nil {
		return "", errBadRequest("url: логин и пароль в адресе не допускаются")
	}
	return u.String(), nil
}
