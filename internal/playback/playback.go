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
}

// NewResolver создаёт resolver.
func NewResolver(cfg *config.Config, profile config.TVProfile, engine torrent.Engine, lg *log.Logger) *Resolver {
	return &Resolver{cfg: cfg, profile: profile, engine: engine, lg: lg}
}

// Profile возвращает текущий профиль ТВ (используется API).
func (r *Resolver) Profile() config.TVProfile { return r.profile }

// SetProfile обновляет профиль (после Sprint 0/ручной правки в веб-морде).
func (r *Resolver) SetProfile(p config.TVProfile) { r.profile = p }

// ErrUnsupported — ТВ не сыграет этот файл ни в одном режиме.
var ErrUnsupported = errors.New("формат не поддерживается телевизором")

// PlanFile решает режим для файла с известными характеристиками.
// durationSec — длительность из каталога (у media_source длительности нет: она хранится в media_item).
func (r *Resolver) PlanFile(ctx context.Context, src store.MediaSource, durationSec float64, srcReq Source) (Plan, error) {
	if src.Missing {
		return Plan{}, fmt.Errorf("файл %s недоступен (missing)", src.Path)
	}
	container := strings.ToLower(strings.TrimPrefix(src.Container, "."))
	vcodec, acodec := strings.ToLower(src.VCodec), strings.ToLower(src.ACodec)

	plan := Plan{StartSec: srcReq.StartSec, FileID: srcReq.FileID, VCodec: vcodec, ACodec: acodec, AudioIdx: srcReq.AudioIdx}
	plan.Duration = durationSec

	// 1. Контейнер/кодек не поддержан вообще → нужен транскод или отказ.
	if container == "" {
		container = "mkv" // контейнер неизвестен: считаем MKV (самый частый случай торрентов)
	}
	videoOK := r.profile.VideoSupported(vcodec, container)
	if !videoOK && vcodec != "" {
		// HEVC в недопустимом контейнере лечится ремуксом (перепаковкой без перекодирования).
		if (vcodec == "hevc" || vcodec == "h265") && r.profile.Video.HEVC {
			plan.Mode, plan.Reason = ModeRemux, "hevc в неподдерживаемом контейнере — перепаковка в MKV/TS"
			return plan, nil
		}
		return Plan{}, fmt.Errorf("%w: видео %s/%s", ErrUnsupported, vcodec, container)
	}

	// 2. Звук: если первая дорожка не поддержана — ремукс; если и это не помогает — транскод.
	audioOK, certain := r.profile.AudioSupported(acodec)
	if acodec != "" && (!audioOK || !certain) {
		plan.Mode, plan.Reason = ModeRemux, "звук "+acodec+" не поддержан или не подтверждён (T-7) — транскод звука в AAC"
	} else {
		plan.Mode, plan.Reason = ModeDirect, "контейнер и кодеки поддержаны"
	}

	// 3. Битрейт выше бюджета канала → транскод (иначе ТВ будет буферизовать бесконечно).
	budget := r.profile.Video.MaxBitrateMbps
	if budget > 0 && src.BitrateKbps > 0 && src.BitrateKbps/1000 > budget {
		plan.Mode = ModeTranscode
		plan.Reason = fmt.Sprintf("битрейт %d Мбит/с выше бюджета %d Мбит/с", src.BitrateKbps/1000, budget)
	}

	// 4. HDR10 не подтверждён (T-6): если файл HDR, а ТВ не подтверждён — транскод в SDR.
	if strings.EqualFold(src.HDR, "hdr10") && r.profile.Video.HDR10 != "true" {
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
	if fi.ID == 0 && len(info.Files) > 0 {
		// fileID не указан — берём самый крупный файл (обычно это и есть фильм).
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
	if s.Generation == 0 {
		s.Generation = 1
	}
	r.mu.Lock()
	r.sessions[s.ID] = &s
	r.mu.Unlock()
	return &s
}

// Get возвращает сессию.
func (r *Registry) Get(id string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[id]
	return s, ok
}

// Update применяет изменения к сессии (позиция/буфер/дропы/состояние).
func (r *Registry) Update(id string, fn func(*Session)) (*Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, false
	}
	fn(s)
	s.LastSeen = time.Now().UTC()
	return s, true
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

// DecideHeartbeat решает, нужно ли переключить режим: если клиент долго буферизует
// или дропает кадры, переводим direct→remux→transcode (docs/05 §3.1, §6).
func DecideHeartbeat(s *Session, buffered, droppedDelta float64) Decision {
	if s.State == "stopped" {
		return Decision{Action: "stop", Reason: "клиент остановил воспроизведение"}
	}
	// Много дропов в direct — почти всегда «ТВ не тянет поток как есть».
	if s.Mode == ModeDirect && droppedDelta > 0 {
		return Decision{Action: "switch_mode", Mode: ModeRemux, Reason: "drops в direct — переходим на HLS-ремукс"}
	}
	// Буферизация в течение нескольких heartbeat подряд — поднимаем режим.
	if buffered < 2 && (s.Mode == ModeDirect || s.Mode == ModeRemux) {
		s.Generation++
		if s.Generation >= 3 && s.Mode == ModeRemux {
			return Decision{Action: "switch_mode", Mode: ModeTranscode, Reason: "буферизация сохраняется — включаем транскод"}
		}
		return Decision{Action: "switch_mode", Mode: ModeRemux, Reason: "малый буфер — перестраиваем поток"}
	}
	return Decision{Action: "none"}
}
