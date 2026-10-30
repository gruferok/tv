// Package tvlink — канал «веб-панель ↔ приложение на ТВ»: очередь команд и зеркало
// состояния (docs/12 §5, ADR-14).
//
// Идея ADR-14: приложение на ТВ — единственный владелец состояния, а пульт и панель
// шлют ОДИН И ТОТ ЖЕ набор команд. Поэтому здесь нет двух «пультов»: есть одна очередь,
// из которой приложение забирает команды long-poll'ом, и одно зеркало состояния,
// которое приложение публикует (POST /api/v1/tv/state), а панель читает.
//
// Команды двух классов:
//   - «ввод» (Key): те же имена, что в client/js/keys.js — панель работает как второй пульт;
//   - «действия» (Action): смысловые команды уровня контента (play, seek, open, …).
//
// Состояние живёт в памяти процесса: это зеркало «что сейчас на экране ТВ», а не
// база. Перезапуск orc = пустое зеркало (панель покажет «нет связи с ТВ»), очередь
// команд теряется — приложение long-poll'ом переподключится и продолжит.
package tvlink

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"orc/internal/log"
)

// Клавиши уровня приложения — имена из client/js/keys.js (CODES).
// Громкость/питание сюда не входят: система ТВ не отдаёт эти ключи приложению,
// они идут уровнем ТВ через internal/tvctl (WS-remote).
var appKeys = map[string]bool{
	"left": true, "right": true, "up": true, "down": true,
	"enter": true, "return": true, "menu": true, "exit": true, "home": true,
	"play": true, "pause": true, "stop": true, "rew": true, "ff": true,
	"red": true, "green": true, "yellow": true, "blue": true,
	"tools": true, "info": true, "chup": true, "chdown": true,
	"0": true, "1": true, "2": true, "3": true, "4": true,
	"5": true, "6": true, "7": true, "8": true, "9": true,
}

// Действия уровня контента (docs/08 §12): быстрый путь к тому, что умеет пульт.
var appActions = map[string]bool{
	"play": true, "pause": true, "resume": true, "stop": true, "seek": true,
	"next": true, "prev": true, "open": true, "back": true, "enter": true,
	"volume": true, "mute": true, "track": true, "toast": true,
	"reload": true, "report_state": true, "set_setting": true,
}

// Ошибки валидации команд (API отвечает 400 BAD_REQUEST).
var (
	ErrUnknownKey    = errors.New("tvlink: неизвестная клавиша приложения")
	ErrUnknownAction = errors.New("tvlink: неизвестное действие")
	ErrEmptyCommand  = errors.New("tvlink: команда пустая")
)

// Command — команда из очереди (docs/08 §12).
type Command struct {
	Seq    int64          `json:"seq"`
	Key    string         `json:"key,omitempty"`    // «ввод»: left/right/up/down/enter/…
	Action string         `json:"action,omitempty"` // «действие»: play/pause/seek/open/…
	Args   map[string]any `json:"args,omitempty"`   // аргументы действия
	Text   string         `json:"text,omitempty"`   // виртуальная клавиатура
	HoldMS int            `json:"holdMs,omitempty"` // удержание клавиши
	At     time.Time      `json:"at"`               // когда команда принята orc
}

// AppState — что за приложение и на каком оно экране.
type AppState struct {
	Version      string         `json:"version"`
	Screen       string         `json:"screen"`
	ScreenParams map[string]any `json:"screenParams,omitempty"`
}

// UIState — где фокус (это и есть «листание», видимое с другой поверхности).
type UIState struct {
	FocusLabel string `json:"focusLabel"`
	ListIndex  int    `json:"listIndex"`
	ListTotal  int    `json:"listTotal"`
	Menu       string `json:"menu"` // hidden | open
}

// PlayState — что играет прямо сейчас.
type PlayState struct {
	Active      bool         `json:"active"`
	Session     string       `json:"session,omitempty"`
	Kind        string       `json:"kind,omitempty"` // torrent | file | online
	Title       string       `json:"title,omitempty"`
	PositionSec float64      `json:"positionSec"`
	DurationSec float64      `json:"durationSec"`
	State       string       `json:"state"` // playing | paused | stopped | buffering
	Mode        string       `json:"mode,omitempty"`
	Audio       string       `json:"audio,omitempty"`
	Subs        string       `json:"subs,omitempty"`
	SubsTracks  []SubsTrack  `json:"subsTracks,omitempty"`
	AudioTracks []AudioTrack `json:"audioTracks,omitempty"`
	BufferedSec int          `json:"bufferedSec"`
}

// NetState — связность (панель показывает, почему команда не доходит).
type NetState struct {
	RttMs        int  `json:"rttMs"`
	OrcReachable bool `json:"orcReachable"`
}

// SubsTrack — дорожка субтитров, доступная на ТВ: панель показывает список,
// а не просит угадать номер (docs/12 §5.5).
type SubsTrack struct {
	Idx   int    `json:"idx"`
	Lang  string `json:"lang"`
	Title string `json:"title,omitempty"`
}

// AudioTrack — дорожка звука (ответ /play): панель показывает список языков,
// а не просит набрать индекс вслепую.
type AudioTrack struct {
	Idx      int    `json:"idx"`
	Lang     string `json:"lang,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Channels int    `json:"channels,omitempty"`
	Chosen   bool   `json:"chosen,omitempty"`
}

// State — зеркало ТВ (docs/12 §5.3). Приложение присылает его как есть.
//
// Accepting = false означает, что пользователь выключил «принимать команды с ПК»
// (Настройки): панель показывает это и не даёт ложной надежды, что команда дойдёт.
type State struct {
	App       AppState   `json:"app"`
	UI        UIState    `json:"ui"`
	Play      *PlayState `json:"play,omitempty"`
	Net       NetState   `json:"net"`
	Accepting bool       `json:"accepting"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// Stats — диагностика канала (для /debug/metrics и логов).
type Stats struct {
	Queued       int       `json:"queued"`
	DeliveredSeq int64     `json:"deliveredSeq"`
	Total        int64     `json:"total"`
	LastStateAt  time.Time `json:"lastStateAt"`
	Stale        bool      `json:"stale"`
}

// StaleAfter — сколько молчания приложения считать «нет связи с ТВ».
// Приложение публикует зеркало раз в секунду (tvlink.stateHz), поэтому пять
// секунд — это пять пропущенных отправок, а не «ТВ завис на секунду».
const StaleAfter = 5 * time.Second

// Hub — очередь команд + зеркало состояния.
type Hub struct {
	lg  *log.Logger
	ttl time.Duration
	max int

	mu          sync.Mutex
	seq         int64
	delivered   int64 // наибольший seq, реально отданный приложению
	epoch       string
	queue       []Command
	state       State
	hasState    bool
	lastStateAt time.Time
	changed     chan struct{} // закрывается при каждом изменении (broadcast для long-poll)
}

// New создаёт канал. ttl — сколько команда живёт в очереди, max — сколько храним.
func New(lg *log.Logger, ttl time.Duration, max int) *Hub {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if max <= 0 {
		max = 200
	}
	return &Hub{lg: lg, ttl: ttl, max: max, epoch: newEpoch(), changed: make(chan struct{})}
}

/*
newEpoch — метка «жизни» очереди: своя у каждого запуска orc.

	Seq живёт только в памяти, поэтому после перезапуска счётчик начинается с
	нуля, а приложение на ТВ присылает since=<старый N> и ждёт номеров больше N —
	то есть не получает НИ ОДНОЙ команды, хотя /tv/state работает. Человек видит
	«панель не управляет ТВ». Эпоха позволяет и серверу, и клиенту заметить
	подмену счётчика, а не гадать.
*/
func newEpoch() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// Epoch — метка текущей жизни очереди (меняется при каждом запуске orc).
func (h *Hub) Epoch() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch
}

// PushKey — команда класса «ввод» (панель = второй пульт).
func (h *Hub) PushKey(key string, holdMs int) (Command, error) {
	if !appKeys[key] {
		return Command{}, fmt.Errorf("%w: %q (допустимо: left/right/up/down/enter/return/menu/exit/home/"+
			"play/pause/stop/rew/ff/red/green/yellow/blue/tools/info/chup/chdown/0..9)", ErrUnknownKey, key)
	}
	if holdMs < 0 {
		holdMs = 0
	}
	if holdMs > 10000 {
		holdMs = 10000
	}
	return h.push(Command{Key: key, HoldMS: holdMs}), nil
}

// PushAction — команда класса «действия».
func (h *Hub) PushAction(action string, args map[string]any) (Command, error) {
	if !appActions[action] {
		return Command{}, fmt.Errorf("%w: %q (допустимо: play/pause/resume/stop/seek/next/prev/open/back/"+
			"enter/volume/mute/track/toast/reload/report_state/set_setting)", ErrUnknownAction, action)
	}
	return h.push(Command{Action: action, Args: args}), nil
}

// PushText — текст для виртуальной клавиатуры приложения.
func (h *Hub) PushText(text string) (Command, error) {
	if text == "" {
		return Command{}, ErrEmptyCommand
	}
	// Режем по рунам: 512 байт посередине кириллической строки дают битый символ.
	if runes := []rune(text); len(runes) > 512 {
		text = string(runes[:512])
	}
	return h.push(Command{Text: text}), nil
}

// push добавляет команду в очередь и будит всех, кто ждёт в Wait.
func (h *Hub) push(cmd Command) Command {
	h.mu.Lock()
	h.seq++
	cmd.Seq = h.seq
	cmd.At = time.Now().UTC()
	h.queue = append(h.queue, cmd)
	h.pruneLocked()
	close(h.changed)
	h.changed = make(chan struct{})
	total := h.seq
	queued := len(h.queue)
	h.mu.Unlock()
	if h.lg != nil {
		h.lg.Debug("ТВ: команда в очереди", "seq", cmd.Seq, "key", cmd.Key, "action", cmd.Action,
			"queued", queued, "total", total)
	}
	return cmd
}

// pruneLocked убирает просроченные и лишние команды (вызывается под мьютексом).
func (h *Hub) pruneLocked() {
	if len(h.queue) == 0 {
		return
	}
	cutoff := time.Now().Add(-h.ttl)
	kept := h.queue[:0]
	for _, cmd := range h.queue {
		if cmd.At.Before(cutoff) {
			continue
		}
		kept = append(kept, cmd)
	}
	h.queue = kept
	if len(h.queue) > h.max {
		h.queue = append([]Command(nil), h.queue[len(h.queue)-h.max:]...)
	}
}

// Wait отдаёт команды новее since. Если новых нет — висит до timeout (long-poll),
// но просыпается сразу, как только команда появилась.
//
// Возвращает пустой срез по таймауту (это норма: приложение тут же переспрашивает)
// и ошибку, если контекст отменён.
func (h *Hub) Wait(ctx context.Context, since int64, timeout time.Duration) ([]Command, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		h.mu.Lock()
		// since впереди нашего счётчика — очередь пережила перезапуск orc и
		// номера начались заново. Без этого приложение не получило бы ни одной
		// команды до собственного перезапуска (находка 34).
		if since > h.seq {
			since = 0
		}
		cmds := h.sinceLocked(since)
		ch := h.changed
		if len(cmds) > 0 && cmds[len(cmds)-1].Seq > h.delivered {
			h.delivered = cmds[len(cmds)-1].Seq
		}
		h.mu.Unlock()
		if len(cmds) > 0 {
			return cmds, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ch: // пришла команда (или состояние — перепроверяем очередь)
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		}
	}
}

// sinceLocked — команды с seq > since (вызывается под мьютексом).
//
// Просроченные (старше ttl) не отдаём: pruneLocked срабатывает только на push,
// поэтому без этой проверки приложение, перезапустившееся с since=0, получило бы
// ключи и действия из прошлого — например «play» десятиминутной давности.
func (h *Hub) sinceLocked(since int64) []Command {
	if since < 0 {
		since = 0
	}
	cutoff := time.Now().Add(-h.ttl)
	out := make([]Command, 0, len(h.queue))
	for _, cmd := range h.queue {
		if cmd.Seq <= since || cmd.At.Before(cutoff) {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// SetState запоминает зеркало ТВ (его присылает приложение, троттлинг 1 Гц).
func (h *Hub) SetState(s State) State {
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = time.Now().UTC()
	}
	h.mu.Lock()
	h.state = s
	h.hasState = true
	h.lastStateAt = time.Now().UTC()
	close(h.changed) // состояние изменилось — панель может перечитать
	h.changed = make(chan struct{})
	h.mu.Unlock()
	return s
}

// State отдаёт текущее зеркало и признак свежести.
//
// stale = true, если приложение молчит дольше пяти секунд: панель должна показать
// «нет связи с ТВ», а не устаревшие данные.
func (h *Hub) State() (State, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.hasState {
		return State{}, false, true
	}
	return h.state, true, time.Since(h.lastStateAt) > StaleAfter
}

// LastStateAt — когда приложение последний раз присылало состояние.
func (h *Hub) LastStateAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastStateAt
}

// Stats — диагностика канала.
func (h *Hub) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Stats{
		Queued: len(h.queue),
		// DeliveredSeq раньше равнялся Total, поэтому по статистике нельзя было
		// понять, дошла ли команда до ТВ (находка 35). Теперь это последний
		// выданный номер: total-delivered = сколько ещё не забрано приложением.
		DeliveredSeq: h.delivered,
		Total:        h.seq,
		LastStateAt:  h.lastStateAt,
		Stale:        !h.hasState || time.Since(h.lastStateAt) > StaleAfter,
	}
}

// ValidKey / ValidAction — для тестов и панели (не обязательны, но удобны).
func ValidKey(key string) bool { return appKeys[key] }

func ValidAction(action string) bool { return appActions[action] }
