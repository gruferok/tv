// Package playback — Playback Resolver и сессии просмотра (docs/06 §5).
//
// Resolver решает, как отдавать конкретный источник конкретному ТВ:
//
//	direct    — файл отдаём как есть (Range на :8002), ТВ играет сам;
//	remux     — видео копируем, звук/субтитры приводим к поддерживаемым (HLS/TS);
//	transcode — полное перекодирование (HLS/TS), когда битрейт/кодек не по профилю.
//
// Правило: сервер никогда не «угадывает оптимистично» — если не уверен, что ТВ сыграет,
// выбирается более безопасный режим (docs/06 §5.3).
package playback

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	"orc/internal/store"
	"orc/internal/torrent"
)

// Mode — режим воспроизведения.
const (
	ModeDirect    = "direct"
	ModeRemux     = "remux"
	ModeTranscode = "transcode"
)

// Source — то, что просит клиент.
type Source struct {
	Type      string `json:"type"` // torrent | file
	Hash      string `json:"hash,omitempty"`
	FileID    int    `json:"fileId,omitempty"`
	MediaID   string `json:"id,omitempty"`
	AudioIdx  int    `json:"audioIdx,omitempty"`
	SubsLang  string `json:"subsLang,omitempty"`
	StartSec  float64 `json:"startPositionSec,omitempty"`
	// Quality — профиль качества из настроек ТВ (агент10 №29); MinMode —
	// требуемый минимум режима при ручном перестроении (агент10 №15).
	Quality string `json:"quality,omitempty"`
	MinMode string `json:"minMode,omitempty"`
}

// Plan — решение resolver'а.
type Plan struct {
	Mode      string  `json:"mode"`
	Reason    string  `json:"reason"`
	StreamURL string  `json:"stream"`
	FileID    int     `json:"fileId,omitempty"`
	Duration  float64 `json:"durationSec"`
	StartSec  float64 `json:"startPositionSec"`
	VCodec    string  `json:"vcodec,omitempty"`
	ACodec    string  `json:"acodec,omitempty"`
	AudioIdx  int     `json:"audioIdx"`
}

// Resolver принимает решения о режиме воспроизведения.
type Resolver struct {
	cfg     *config.Config
	profile config.TVProfile
	engine  torrent.Engine
	lg      *log.Logger

	/* lifts — «поднятые» режимы по источникам: после switch_mode сервер обязан
	   помнить, что этот источник на этом ТВ уже не тянет direct. Без этого
	   следующий POST /play снова выбирал direct по тем же характеристикам файла,
	   и клиент перестраивал поток по кругу каждые 10 с (ревью 25.10.2026, раунд 9). */
	mu    sync.Mutex
	lifts map[string]liftEntry
}

// liftTTL — сколько живёт «поднятый» режим. Через 10 минут пробуем снова direct:
// причиной могла быть временная просадка сети, а не сам файл.
const liftTTL = 10 * time.Minute

type liftEntry struct {
	mode  string
	until time.Time
}

// NewResolver создаёт resolver.
func NewResolver(cfg *config.Config, profile config.TVProfile, engine torrent.Engine, lg *log.Logger) *Resolver {
	return &Resolver{cfg: cfg, profile: profile, engine: engine, lg: lg, lifts: map[string]liftEntry{}}
}

// modeRank — «тяжесть» режима: переключаться можно только вверх.
func modeRank(mode string) int {
	switch mode {
	case ModeTranscode:
		return 2
	case ModeRemux:
		return 1
	case ModeDirect:
		return 0
	}
	return -1
}

// SourceKey — стабильный ключ источника для lifts (совпадает с resume-ключом клиента).
func SourceKey(s *Session) string {
	if s == nil {
		return ""
	}
	if s.Hash != "" {
		return "t:" + s.Hash + ":" + itoa(s.FileID)
	}
	if s.SourceID != "" {
		return "f:" + s.SourceID
	}
	return ""
}

// sourceKeyMedia — ключ источника по записи каталога (для PlanFile/PlanTorrent).
func sourceKeyMedia(src store.MediaSource) string {
	if src.TorrentHash != "" {
		return "t:" + src.TorrentHash + ":" + itoa(src.FileIndex)
	}
	if src.ID != "" {
		return "f:" + src.ID
	}
	return ""
}

// Lift запоминает, что для источника нужен режим не ниже mode (вызывается API
// при switch_mode, чтобы следующий /play не откатился назад).
func (r *Resolver) Lift(key, mode string) {
	if r == nil || key == "" || modeRank(mode) < 0 {
		return
	}
	r.mu.Lock()
	if r.lifts == nil {
		r.lifts = map[string]liftEntry{}
	}
	cur, ok := r.lifts[key]
	if !ok || modeRank(mode) > modeRank(cur.mode) || cur.until.Before(time.Now()) {
		r.lifts[key] = liftEntry{mode: mode, until: time.Now().Add(liftTTL)}
	}
	r.mu.Unlock()
	if r.lg != nil {
		r.lg.Info("режим источника поднят после switch_mode", "source", key, "mode", mode)
	}
}

// lifted возвращает действующий «поднятый» режим для источника (или "").
func (r *Resolver) lifted(key string) string {
	if r == nil || key == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.lifts[key]
	if !ok {
		return ""
	}
	if e.until.Before(time.Now()) {
		delete(r.lifts, key)
		return ""
	}
	return e.mode
}

// applyLift не даёт плану откатиться ниже уже поднятого режима.
func (r *Resolver) applyLift(plan *Plan, src store.MediaSource) {
	lifted := r.lifted(sourceKeyMedia(src))
	if lifted == "" || modeRank(lifted) <= modeRank(plan.Mode) {
		return
	}
	if plan.Reason != "" {
		plan.Reason += "; "
	}
	plan.Reason += "режим поднят после switch_mode → " + lifted
	plan.Mode = lifted
}

// itoa — маленький помощник, чтобы не тянуть strconv в этом файле.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// Profile возвращает текущий профиль ТВ (используется API).
func (r *Resolver) Profile() config.TVProfile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.profile
}

// SetProfile обновляет профиль (после правки бюджета канала в веб-морде).
//
// Раньше профиль копировался один раз при старте, а PUT /api/v1/config менял
// только копию в API: панель показывала новый бюджет, а resolver до перезапуска
// orc продолжал решать по старому (ревью 25.10.2026, раунд 9).
func (r *Resolver) SetProfile(p config.TVProfile) {
	r.mu.Lock()
	r.profile = p
	r.mu.Unlock()
}

// ErrUnsupported — ТВ не сыграет этот файл ни в одном режиме.
// planFile больше не возвращает его для неподдержанных кодеков (R9-09:
// неподдержанный кодек лечится транскодом); маркер остаётся для случая
// «транскод невозможен» (например, нет ffmpeg) и классификации API.
var ErrUnsupported = errors.New("формат не поддерживается телевизором")

// containerInProfile — есть ли контейнер в списке поддерживаемых профиля.
func containerInProfile(p config.TVProfile, container string) bool {
	for _, c := range p.Containers {
		if strings.EqualFold(strings.TrimSpace(c), container) {
			return true
		}
	}
	return false
}

// PlanFile решает режим для файла с известными характеристиками.
// durationSec — длительность из каталога (у media_source длительности нет: она хранится в media_item).
//
// Решение принимается по характеристикам файла, а затем поднимается до уже
// известного «пола» источника (см. applyLift): повторный /play после switch_mode
// обязан вернуть тот же или более тяжёлый режим, иначе клиент зацикливается.
func (r *Resolver) PlanFile(ctx context.Context, src store.MediaSource, durationSec float64, srcReq Source) (Plan, error) {
	plan, err := r.planFile(ctx, src, durationSec, srcReq)
	if err != nil {
		return plan, err
	}
	/* Клиент при ручном «Перестроить поток» просит минимум режима — поднимаем
	   пол того же источника ДО расчёта applyLift: иначе повторный /play после
	   ошибки возвращал тот же direct (агент10 №15). */
	if srcReq.MinMode != "" {
		r.Lift(sourceKeyMedia(src), srcReq.MinMode)
	}
	r.applyLift(&plan, src)
	return plan, nil
}

// planFile — чистое решение по характеристикам источника, без памяти о прошлых попытках.
func (r *Resolver) planFile(ctx context.Context, src store.MediaSource, durationSec float64, srcReq Source) (Plan, error) {
	if src.Missing {
		return Plan{}, fmt.Errorf("файл %s недоступен (missing)", src.Path)
	}
	container := strings.ToLower(strings.TrimPrefix(src.Container, "."))
	vcodec, acodec := strings.ToLower(src.VCodec), strings.ToLower(src.ACodec)
	// Профиль читаем одним снимком под замком: его правит веб-морда (SetProfile).
	profile := r.Profile()

	plan := Plan{StartSec: srcReq.StartSec, FileID: srcReq.FileID, VCodec: vcodec, ACodec: acodec, AudioIdx: srcReq.AudioIdx}
	plan.Duration = durationSec

	// 1. Контейнер/кодек не поддержан вообще → нужен транскод или отказ.
	if container == "" {
		container = "mkv" // контейнер неизвестен: считаем MKV (самый частый случай торрентов)
	}
	/* Порядок решений по видео (таблица сценариев — аг.6 №13):
	   пустой кодек → не угадываем; неподдержанный → транскод; hevc-в-чужом
	   контейнере → ремукс, но БЕЗ раннего выхода — бюджет и HDR ниже должны
	   ещё поднять режим (агент10 №11). Раньше remux-ветка возвращалась сразу
	   и HEVC-файл выше бюджета шёл remux'ом до буферизации на ТВ. */
	videoOK := profile.VideoSupported(vcodec, container)
	videoDecided := ""
	switch {
	case vcodec == "":
		// Кодеки неизвестны (скан без probe/ffprobe не ответил) — не подсовываем
		// direct вопреки обещанию «сервер никогда не угадывает оптимистично»
		// (R9-08, аг.6 №13): контейнер профиля — ремукс, чужой — транскод.
		if containerInProfile(profile, container) {
			videoDecided = ModeRemux
			plan.Reason = "кодеки неизвестны — ремукс (звук перекладываем в AAC)"
		} else {
			videoDecided = ModeTranscode
			plan.Reason = "кодеки неизвестны и контейнер " + container + " вне списка профиля — транскод"
		}
	case !videoOK && (vcodec == "hevc" || vcodec == "h265") && profile.Video.HEVC:
		// HEVC в недопустимом контейнере лечится ремуксом (перепаковкой без
		// перекодирования); бюджет/HDR проверяются ниже (агент10 №11).
		videoDecided = ModeRemux
		plan.Reason = "hevc в неподдерживаемом контейнере — перепаковка в MKV/TS"
	case !videoOK:
		// Неподдержанный кодек лечится транскодом: ffmpeg на ПК есть, а отказ
		// 409 делал библиотеку .avi/.mkv с XviD/VP9 неиграбельной целиком
		// (R9-09). Отказ ErrUnsupported остаётся для будущей проверки
		// «транскод невозможен», а не для отсутствия профиля.
		videoDecided = ModeTranscode
		plan.Reason = fmt.Sprintf("видео %s/%s не поддержано профилем — перекодируем (транскод)", vcodec, container)
	}
	if videoDecided != "" {
		plan.Mode = videoDecided
	} else {
		// 2. Звук: если первая дорожка не поддержана или неизвестна — ремукс
		// (звук в AAC в любом HLS-режиме уже перекладывается); иначе direct.
		audioOK, certain := profile.AudioSupported(acodec)
		if acodec == "" {
			plan.Mode = ModeRemux
			plan.Reason = "кодек звука неизвестен — ремукс (звук перекладываем в AAC)"
		} else if !audioOK || !certain {
			plan.Mode = ModeRemux
			plan.Reason = "звук " + acodec + " не поддержан или не подтверждён (T-7) — транскод звука в AAC"
		} else {
			plan.Mode, plan.Reason = ModeDirect, "контейнер и кодеки поддержаны"
		}
	}

	// 3. Битрейт выше бюджета канала → транскод (иначе ТВ будет буферизовать бесконечно).
	// Деление float: раньше int-деление 63,9 Мбит округляло вниз и пропускало
	// превышение (агент10 №12).
	budget := profile.Video.MaxBitrateMbps
	/* Профиль «Экономия» из настроек ТВ — жёсткий потолок 20 Мбит (агент10 №29:
	   выбор качества раньше не доходил до сервера вовсе). Остальные профили
	   (up1080/up4k) без разрешения источника в БД применяются как профиль. */
	if srcReq.Quality == "save" && (budget == 0 || budget > 20) {
		budget = 20
	}
	if budget > 0 && src.BitrateKbps > 0 && float64(src.BitrateKbps)/1000 > float64(budget) {
		plan.Mode = ModeTranscode
		plan.Reason = fmt.Sprintf("битрейт %.1f Мбит/с выше бюджета %d Мбит/с", float64(src.BitrateKbps)/1000, budget)
	}

	// 4. HDR10 не подтверждён (T-6): если файл HDR, а ТВ не подтверждён — транскод в SDR.
	if strings.EqualFold(src.HDR, "hdr10") && profile.Video.HDR10 != "true" {
		plan.Mode = ModeTranscode
		plan.Reason = "HDR10 не подтверждён на этом ТВ (тест T-6) — переводим в SDR"
	}
	if plan.Mode == "" {
		plan.Mode = ModeDirect
	}
	_ = ctx
	return plan, nil
}

// PlanTorrent решает режим для файла внутри раздачи: сначала спрашиваем ffprobe по файлу.
func (r *Resolver) PlanTorrent(ctx context.Context, info torrent.Info, fileID int, srcReq Source) (Plan, error) {
	fi := torrent.FileInfo{}
	for _, f := range info.Files {
		if f.ID == fileID {
			fi = f
			break
		}
	}
	if fi.ID == 0 && fileID > 0 {
		// Явно запрошенный, но не найденный файл отклоняем: раньше молча
		// брался крупнейший — «fileId=999» тихо смотрел чужой фильм
		// (агент10 №21; ключ источника при этом был бы от запрошенного — R7-14).
		return Plan{}, fmt.Errorf("%w: файл %d не найден в раздаче", torrent.ErrNotFound, fileID)
	}
	if fi.ID == 0 && len(info.Files) > 0 {
		// fileID не указан (0) — берём самый крупный файл (обычно это и есть фильм).
		for _, f := range info.Files {
			if f.Size > fi.Size {
				fi = f
			}
		}
	}
	if fi.ID == 0 {
		return Plan{}, torrent.ErrNotReady
	}
	if probed, err := r.engine.ProbeFile(ctx, info.Hash, fi.ID); err == nil {
		fi.VCodec, fi.ACodec = probed.VCodec, probed.ACodec
		fi.BitrateKbps, fi.DurationSec = probed.BitrateKbps, probed.DurationSec
	}
	src := store.MediaSource{
		Type: "torrent", TorrentHash: info.Hash, FileIndex: fi.ID,
		Container: extOf(fi.Path), VCodec: fi.VCodec, ACodec: fi.ACodec, BitrateKbps: fi.BitrateKbps,
	}
	plan, err := r.PlanFile(ctx, src, float64(fi.DurationSec), srcReq)
	if err != nil {
		return plan, err
	}
	plan.FileID = fi.ID
	if fi.DurationSec > 0 {
		plan.Duration = float64(fi.DurationSec)
	}
	return plan, nil
}

func extOf(path string) string {
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return ""
	}
	return strings.ToLower(path[i+1:])
}

// ---------- сессии ----------

// Session — активная сессия просмотра.
type Session struct {
	ID           string    `json:"session"`
	Mode         string    `json:"mode"`
	TVProfile    string    `json:"-"`
	SourceType   string    `json:"sourceType"`
	Hash         string    `json:"hash,omitempty"`
	FileID       int       `json:"fileId,omitempty"`
	MediaID      string    `json:"mediaItemId,omitempty"`
	SourceID     string    `json:"mediaSourceId,omitempty"`
	StartSec     float64   `json:"startPositionSec"`
	PositionSec  float64   `json:"positionSec"`
	BufferedSec  float64   `json:"bufferedSec"`
	Dropped      int       `json:"droppedFrames"`
	State        string    `json:"state"`
	Generation   int       `json:"generation"`
	CreatedAt    time.Time `json:"createdAt"`
	LastSeen     time.Time `json:"lastSeen"`
	StreamURL    string    `json:"stream"`
	AudioIdx     int       `json:"audioIdx"`
	SubsLang     string    `json:"subsLang,omitempty"`
}

// Registry хранит сессии в памяти (переживать перезапуск не обязаны: клиент перезапросит /play).
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	lg       *log.Logger
}

// NewRegistry создаёт реестр сессий.
func NewRegistry(lg *log.Logger) *Registry {
	return &Registry{sessions: map[string]*Session{}, lg: lg}
}

// New создаёт сессию и регистрирует её.
func (r *Registry) New(s Session) *Session {
	if s.ID == "" {
		s.ID = store.NewID("s")
	}
	now := time.Now().UTC()
	s.CreatedAt, s.LastSeen, s.State = now, now, "starting"
	// Generation — счётчик подряд идущих heartbeat с признаками голодания
	// (см. StarvingSignal). Новая сессия начинает с нуля: предыдущие переключения
	// уже учтены в lifts resolver'а, а не в счётчике.
	s.Generation = 0
	r.mu.Lock()
	r.sessions[s.ID] = &s
	r.mu.Unlock()
	return &s
}

// Get возвращает КОПИЮ сессии: раньше отдавался указатель на изменяемый
// объект сразу после снятия блокировки — параллельные Update/чтения гонялись
// между горутинами (агент10 №26, аг.5 №22: go test -race воспроизводил).
func (r *Registry) Get(id string) (Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *s, true
}

// Update применяет изменения к сессии (позиция/буфер/дропы/состояние) и
// отдаёт КОПИЮ результата: читать поля вне этого потока снаружи лока больше
// нельзя (снимок берётся под той же блокировкой).
func (r *Registry) Update(id string, fn func(*Session)) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return Session{}, false
	}
	fn(s)
	s.LastSeen = time.Now().UTC()
	return *s, true
}

// Remove закрывает сессию.
func (r *Registry) Remove(id string) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

// List отдаёт все активные сессии (для диагностики).
func (r *Registry) List() []Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, *s)
	}
	return out
}

// Reap закрывает сессии без heartbeat дольше ttl (30 с, docs/06 §6).
func (r *Registry) Reap(ttl time.Duration) []string {
	cut := time.Now().UTC().Add(-ttl)
	var closed []string
	r.mu.Lock()
	for id, s := range r.sessions {
		if s.LastSeen.Before(cut) {
			closed = append(closed, id)
			delete(r.sessions, id)
		}
	}
	r.mu.Unlock()
	if len(closed) > 0 && r.lg != nil {
		r.lg.Info("сессии закрыты по таймауту heartbeat", "count", len(closed))
	}
	return closed
}

// Decision — что сервер советует клиенту по итогам heartbeat.
type Decision struct {
	Action string `json:"action"` // none | switch_mode | stop
	Mode   string `json:"mode,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// StarvingSignal сообщает, есть ли у нас достоверный признак «ТВ не успевает».
//
// Важно: отсутствие данных — это НЕ голодание. Клиент на AVPlay не умеет отдавать
// объём буфера в секундах и присылает bufferedSec=0; раньше это считалось
// «буфер меньше 2 с», сервер на каждом heartbeat отвечал switch_mode, клиент
// пересоздавал сессию — и поток перезапускался каждые 10 с. Достоверные признаки:
//   - bufferedSec > 0 и меньше двух секунд (клиент реально измерил буфер);
//   - state=buffering (AVPlay сам сообщил onbufferingstart).
func StarvingSignal(buffered float64, state string) bool {
	if strings.EqualFold(state, "buffering") {
		return true
	}
	return buffered > 0 && buffered < 2
}

// DecideHeartbeat решает, нужно ли переключить режим: если клиент долго буферизует
// или дропает кадры, переводим direct→remux→transcode (docs/05 §3.1, §6).
//
// Функция не меняет сессию: счётчик s.Generation (сколько heartbeat подряд
// сигналят о голодании) ведёт handleHeartbeat под замком реестра.
// Переключение имеет смысл только когда есть куда расти: в transcode расти некуда.
func DecideHeartbeat(s *Session, buffered, droppedDelta float64) Decision {
	if s.State == "stopped" {
		return Decision{Action: "stop", Reason: "клиент остановил воспроизведение"}
	}
	// Пауза и подготовка — не повод что-то перестраивать: поток не играет не
	// из-за нехватки скорости, а потому что его остановил человек.
	if s.State == "paused" || s.State == "preparing" || s.State == "starting" {
		return Decision{Action: "none"}
	}
	// Дропы в direct — почти всегда «ТВ не тянет поток как есть».
	if s.Mode == ModeDirect && droppedDelta > 0 {
		return Decision{Action: "switch_mode", Mode: ModeRemux, Reason: "drops в direct — переходим на HLS-ремукс"}
	}
	if s.Mode == ModeTranscode {
		return Decision{Action: "none"} // выше некуда, перестраивать незачем
	}
	// Торрент, который ещё качается, буферизует из-за роя, а не из-за формата:
	// ремукс/транскод ждут те же куски, зато уводят с рабочего direct на
	// GST-путь. «Смотреть, пока качается» должно переживать буферизацию на
	// месте (полевой разбор 25.10.2026). Дропы кадров выше по-прежнему
	// переключают: это признак, что не тянет декодер ТВ.
	if s.SourceType == "torrent" {
		return Decision{Action: "none"}
	}
	if StarvingSignal(buffered, s.State) {
		if s.Mode == ModeRemux && s.Generation >= 3 {
			return Decision{Action: "switch_mode", Mode: ModeTranscode, Reason: "буферизация сохраняется — включаем транскод"}
		}
		return Decision{Action: "switch_mode", Mode: ModeRemux, Reason: "малый буфер — перестраиваем поток"}
	}
	return Decision{Action: "none"}
}
