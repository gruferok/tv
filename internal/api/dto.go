package api

import (
	"time"

	"orc/internal/config"
	"orc/internal/jobs"
	orcnet "orc/internal/net"
	"orc/internal/torrent"
	"orc/internal/tvlink"
)

// HealthServiceDTO описывает здоровье одной службы и число её перезапусков под надзором Watchdog (P-30).
type HealthServiceDTO struct {
	State         string `json:"state"` // ok | degraded | down | disabled | unknown
	Reason        string `json:"reason,omitempty"`
	Restarts      int    `json:"restarts,omitempty"`
	LastRestartAt string `json:"lastRestartAt,omitempty"`
}

// HealthMemoryDTO сообщает текущее потребление памяти процесса orc;
// оценка утечек за 30 мин помечается как "runtime" (проверяется на физическом стенде, P-30).
type HealthMemoryDTO struct {
	AllocBytes uint64 `json:"allocBytes"`
	SysBytes   uint64 `json:"sysBytes"`
	Soak30m    string `json:"soak30m"` // runtime
	Note       string `json:"note,omitempty"`
}

// HealthResponse — GET /api/v1/health (docs/08 §2). Без токена.
type HealthResponse struct {
	ORC        string `json:"orc"`
	TorrServer string `json:"torrserver"`
	// TorrServerError — текст последней ошибки мотора (без секретов: клиент
	// показывает его на экране «Диагностика»).
	TorrServerError string                      `json:"torrserverError,omitempty"`
	Core            string                      `json:"core"`
	CoreError       string                      `json:"coreError,omitempty"`
	DNS             string                      `json:"dns"`
	DNSError        string                      `json:"dnsError,omitempty"`
	Browser         string                      `json:"browser,omitempty"`
	BrowserError    string                      `json:"browserError,omitempty"`
	FFmpeg          string                      `json:"ffmpeg,omitempty"`
	FFmpegError     string                      `json:"ffmpegError,omitempty"`
	Services        map[string]HealthServiceDTO `json:"services,omitempty"`
	Memory          *HealthMemoryDTO            `json:"memory,omitempty"`
	Version         string                      `json:"version"`
	Net             HealthNet                   `json:"net"`
	KillSwitch      *orcnet.KillSwitchStatus    `json:"killSwitch,omitempty"`
	UptimeSec       int64                       `json:"uptime_sec"`
}

// HealthNet — сетевая часть health: связь и режим шлюза.
type HealthNet struct {
	LinkMbps   int    `json:"link_mbps"`
	Forwarding string `json:"forwarding"`
	LanIf      string `json:"lan_if"`
	Delivery   string `json:"delivery,omitempty"`
	KillSwitch string `json:"killSwitch,omitempty"`
}

// TVProfileResponse — GET /api/v1/tv-profile. Профиль описывает, что умеет ТВ.
type TVProfileResponse struct {
	config.TVProfile
	// BudgetHint объясняет, откуда взялся maxBitrateMbps (docs/06 §3).
	BudgetHint string `json:"budgetHint"`
}

// JobResponse — GET /api/v1/jobs/{id}.
type JobResponse = jobs.Job

// TVStateResponse — GET /api/v1/tv/state: зеркало ТВ плюс свежесть данных (docs/08 §12).
//
// has = false означает, что приложение ещё ни разу не присылало состояние;
// stale = true — приложение молчит дольше пяти секунд (ТВ выключен или потерял сеть).
type TVStateResponse struct {
	Has     bool         `json:"has"`
	Stale   bool         `json:"stale"`
	AgeMs   int64        `json:"ageMs"`
	State   tvlink.State `json:"state"`
	Updated time.Time    `json:"updated"`
}

// FilesResponse — GET /api/v1/files.
type FilesResponse struct {
	Path    string         `json:"path"`
	Roots   []string       `json:"roots"`
	Entries []fileEntryDTO `json:"entries"`
	Jobs    []JobResponse  `json:"runningJobs,omitempty"`
}

// fileEntryDTO — элемент «полки файлов».
type fileEntryDTO struct {
	Type  string `json:"type"` // dir | file
	Name  string `json:"name"`
	Path  string `json:"path"`
	ID    string `json:"id,omitempty"`
	Size  int64  `json:"size,omitempty"`
	MTime string `json:"mtime,omitempty"`
	Media bool   `json:"media"`
}

// TorrentDTO — раздача для экрана «Загрузки».
type TorrentDTO struct {
	Hash     string  `json:"hash"`
	Title    string  `json:"title"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	DownBPS  int64   `json:"downBps"`
	UpBPS    int64   `json:"upBps"`
	Seeds    int     `json:"seeds"`
	Peers    int     `json:"peers"`
	// Stat/InDB — статус TorrServer. InDB=true означает «раздача есть в БД мотора,
	// но не загружена в память» (stat 5): нули по скоростям и сидам в этом случае
	// ничего не значат, и интерфейс обязан написать это словами (issue 1, 2026-10-25).
	Stat  int                `json:"stat"`
	InDB  bool               `json:"inDb"`
	Files []torrent.FileInfo `json:"files,omitempty"`
}

// TorrentsResponse — GET /api/v1/torrents.
// AddTorrentRequest — POST /api/v1/torrents.
type AddTorrentRequest struct {
	Magnet   string `json:"magnet,omitempty"`
	Title    string `json:"title,omitempty"`
	SaveToDB bool   `json:"saveToDb,omitempty"`
}

// AddTorrentResponse — ответ на добавление (клиент может опрашивать статус).
type AddTorrentResponse struct {
	Hash     string  `json:"hash"`
	Title    string  `json:"title"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	Files    int     `json:"files"`
	Ready    bool    `json:"ready"`
}

// PreloadRequest — POST /api/v1/torrents/{hash}/preload.
type PreloadRequest struct {
	FileID  int `json:"fileId"`
	Seconds int `json:"seconds"`
}

// PlayRequest — POST /api/v1/play (docs/08 §5).
type PlayRequest struct {
	Source           PlaySource `json:"source"`
	AudioTrack       int        `json:"audioTrack,omitempty"`
	SubsTrack        string     `json:"subsTrack,omitempty"`
	StartPositionSec float64    `json:"startPositionSec,omitempty"`
	ForceMode        string     `json:"forceMode,omitempty"`
	Quality          string     `json:"quality,omitempty"`
}

// PlaySource — источник воспроизведения (файл на диске, файл в раздаче или онлайн-страница).
type PlaySource struct {
	Type      string `json:"type"`                // torrent | file | online
	Hash      string `json:"hash,omitempty"`      // для torrent
	FileID    int    `json:"fileId,omitempty"`    // для torrent
	ID        string `json:"id,omitempty"`        // для file (f_55)
	URL       string `json:"url,omitempty"`       // для online (https://…)
	BrowserID string `json:"browserId,omitempty"` // для online (уже открытая вкладка b_1)
}

// BrowserOpenRequest — тело POST /api/v1/browser/open (docs/08 §13).
type BrowserOpenRequest struct {
	URL string `json:"url"`
}

// PlayResponse — ответ на /play: где играть и в каком режиме.
type PlayResponse struct {
	Session          string        `json:"session"`
	Mode             string        `json:"mode"`
	FileID           int           `json:"fileId,omitempty"`
	Stream           string        `json:"stream"`
	DurationSec      float64       `json:"durationSec"`
	StartPositionSec float64       `json:"startPositionSec"`
	BaseOffsetSec    float64       `json:"baseOffsetSec"`
	Reason           string        `json:"reason,omitempty"`
	Audio            []TrackDTO    `json:"audio,omitempty"`
	Subs             []SubtitleDTO `json:"subs,omitempty"`
	RetryAfterSec    int           `json:"retryAfterSec,omitempty"`
}

// TrackDTO — аудиодорожка.
type TrackDTO struct {
	Idx      int    `json:"idx"`
	Lang     string `json:"lang,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Channels int    `json:"channels,omitempty"`
	Chosen   bool   `json:"chosen"`
}

// SubtitleDTO — дорожка субтитров.
type SubtitleDTO struct {
	Lang    string `json:"lang"`
	Title   string `json:"title,omitempty"`
	URL     string `json:"url,omitempty"`
	Default bool   `json:"default"`
}

// ProgressRequest — POST /api/v1/progress (батч, клиент шлёт раз в 10 с).
type ProgressRequest struct {
	Items []ProgressItemDTO `json:"items"`
}

// ProgressItemDTO — один элемент батча.
type ProgressItemDTO struct {
	Session     string  `json:"session"`
	PositionSec float64 `json:"positionSec"`
	DurationSec float64 `json:"durationSec,omitempty"`
	State       string  `json:"state,omitempty"`
}

// ProgressResponse — ответ на батч прогресса.
type ProgressResponse struct {
	Saved int `json:"saved"`
}

// HeartbeatRequest — POST /api/v1/play/{session}/heartbeat.
type HeartbeatRequest struct {
	PositionSec   float64 `json:"positionSec"`
	BufferedSec   float64 `json:"bufferedSec"`
	DroppedFrames int     `json:"droppedFrames"`
	State         string  `json:"state"` // playing|paused|buffering|stopped
}

// HeartbeatResponse — что сервер советует клиенту делать дальше.
type HeartbeatResponse struct {
	Action string `json:"action"` // none|switch_mode|stop
	Mode   string `json:"mode,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// StopRequest — POST /api/v1/play/{session}/stop.
type StopRequest struct {
	PositionSec float64 `json:"positionSec"`
	Reason      string  `json:"reason,omitempty"` // user|error|end
}

// PlayerErrorRequest — POST /api/v1/play/{session}/error.
type PlayerErrorRequest struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// MetaSchemaResponse — GET /api/v1/meta/schema: клиент узнаёт набор кодов ошибок и версии.
type MetaSchemaResponse struct {
	APIVersion   string         `json:"apiVersion"`
	ORCVersion   string         `json:"orcVersion"`
	AuthDisabled bool           `json:"authDisabled"`
	ErrorCodes   []string       `json:"errorCodes"`
	Modes        []string       `json:"playbackModes"`
	States       []string       `json:"jobStates"`
	Ports        map[string]int `json:"ports"`
}

// ConfigResponse — GET /api/v1/config: конфиг с замаскированными секретами.
type ConfigResponse struct {
	Version    int             `json:"version"`
	HTTP       config.HTTP     `json:"http"`
	DNS        config.DNS      `json:"dns"`
	Core       config.Core     `json:"core"`
	Delivery   config.Delivery `json:"delivery"`
	Files      config.Files    `json:"files"`
	Catalog    maskedCatalog   `json:"catalog"`
	Search     maskSearch      `json:"search"`
	TorrServer maskedTorr      `json:"torrserver"`
	FFmpeg     config.FFmpeg   `json:"ffmpeg"`
	Playback   config.Playback `json:"playback"`
	Jobs       config.Jobs     `json:"jobs"`
	Log        config.LogCfg   `json:"log"`
	Warnings   []string        `json:"warnings,omitempty"`
}

type maskedCatalog struct {
	Provider    string `json:"provider"`
	BaseURL     string `json:"baseUrl"`
	Language    string `json:"language"`
	PosterWidth int    `json:"posterWidth"`
	CacheDir    string `json:"cacheDir"`
	HasTMDBKey  bool   `json:"hasTmdbKey"`
}

type maskSearch struct {
	Indexers []string `json:"indexers"`
}

type maskedTorr struct {
	Addr           string `json:"addr"`
	CacheSizeMb    int    `json:"cacheSizeMb"`
	DiskCacheMb    int    `json:"diskCacheMb"`
	PreloadPercent int    `json:"preloadPercent"`
	DisableUpload  bool   `json:"disableUpload"`
}

// DebugMetricsResponse — GET /api/v1/debug/metrics.
type DebugMetricsResponse struct {
	UptimeSec   int64          `json:"uptimeSec"`
	Requests    int64          `json:"requests"`
	Errors5xx   int64          `json:"errors5xx"`
	Goroutines  int            `json:"goroutines"`
	HeapAllocMb float64        `json:"heapAllocMb"`
	Jobs        map[string]int `json:"jobs"`
	Sessions    int            `json:"sessions"`
	BudgetMbps  int            `json:"budgetMbps"`
	Extra       map[string]any `json:"extra,omitempty"`
}

// DebugBundleResponse — GET /api/v1/debug/bundle: то, что можно приложить к обращению.
type DebugBundleResponse struct {
	Version  string         `json:"version"`
	Config   ConfigResponse `json:"config"`
	Logs     []LogEntryDTO  `json:"logs"`
	Jobs     []JobResponse  `json:"jobs"`
	Sessions []SessionDTO   `json:"sessions"`
	Torrent  map[string]any `json:"torrent"`
}

// SessionDTO — активная сессия просмотра (для диагностики).
type SessionDTO struct {
	Session     string    `json:"session"`
	Mode        string    `json:"mode"`
	State       string    `json:"state"`
	PositionSec float64   `json:"positionSec"`
	GeneratedAt time.Time `json:"createdAt"`
}

// LogEntryDTO — запись лога (секреты уже замаскированы логгером).
type LogEntryDTO struct {
	Time  time.Time      `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// ClientLogEntry — тело POST /api/v1/client-log: сообщение клиента ТВ о себе.
//
// Поля намеренно свободные (все с omitempty): клиент шлёт то, что у него есть,
// а сервер не должен отвергать сообщение об ошибке из-за незнакомого поля.
type ClientLogEntry struct {
	Stage   string `json:"stage,omitempty"`   // boot|loader|fail|ready|view|player
	Message string `json:"message,omitempty"` // короткая причина для человека
	Detail  string `json:"detail,omitempty"`  // подробности: стек/шаги/модуль
	Version string `json:"version,omitempty"` // версия клиента из version.json
	State   string `json:"state,omitempty"`   // loading|ready|failed
	Env     string `json:"env,omitempty"`     // окружение одной строкой (UA, tizen, avplay)
}

// ClientLogEntryDTO — запись журнала клиента ТВ на стороне сервера.
type ClientLogEntryDTO struct {
	Time    time.Time `json:"time"`
	Stage   string    `json:"stage,omitempty"`
	Message string    `json:"message,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	Version string    `json:"version,omitempty"`
	State   string    `json:"state,omitempty"`
	Env     string    `json:"env,omitempty"`
	Client  string    `json:"client,omitempty"` // адрес клиента (ТВ/панель)
}

// ClientLogResponse — GET /api/v1/client-log.
type ClientLogResponse struct {
	Entries []ClientLogEntryDTO `json:"entries"`
	LastAt  *time.Time          `json:"lastAt,omitempty"`
}

// HomeSourceDTO — единое описание источника для запуска из GET /api/v1/home и /continue (docs/08 §3, P-17).
type HomeSourceDTO struct {
	Type      string `json:"type"` // file | torrent | online
	ID        string `json:"id,omitempty"`
	Hash      string `json:"hash,omitempty"`
	FileID    int    `json:"fileId,omitempty"`
	URL       string `json:"url,omitempty"`
	BrowserID string `json:"browserId,omitempty"`
}

// HomeResponse — GET /api/v1/home (docs/08 §3, P-17).
//
// Отдаёт четыре канонические секции (continue, torrents, files, online) и как
// массив sections, и именованными полями верхнего уровня, плюс Status с честными
// причинами пустоты для экрана ТВ и веб-морды.
type HomeResponse struct {
	Limit    int           `json:"limit"`
	Sections []HomeSection `json:"sections"`
	Continue []HomeItem    `json:"continue"`
	Torrents []HomeItem    `json:"torrents"`
	Files    []HomeItem    `json:"files"`
	Online   []HomeItem    `json:"online"`
	Status   HomeStatus    `json:"status"`
}

// HomeSection — полка «Главной».
type HomeSection struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Items []HomeItem `json:"items"`
}

// HomeItem — единая форма карточки на полке (id, заголовок, постер, прогресс, источник).
type HomeItem struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Poster      string         `json:"poster"`
	Progress    float64        `json:"progress"`
	Source      *HomeSourceDTO `json:"source,omitempty"`
	Kind        string         `json:"kind"`
	SourceID    string         `json:"sourceId,omitempty"`
	MediaID     string         `json:"mediaItemId,omitempty"`
	Hash        string         `json:"hash,omitempty"`
	FileID      int            `json:"fileId,omitempty"`
	Playable    bool           `json:"playable,omitempty"`
	URL         string         `json:"url,omitempty"`
	BrowserID   string         `json:"browserId,omitempty"`
	Path        string         `json:"path,omitempty"`
	Year        int            `json:"year,omitempty"`
	Size        int64          `json:"size,omitempty"`
	PositionSec float64        `json:"positionSec,omitempty"`
	DurationSec float64        `json:"durationSec,omitempty"`
	Badge       string         `json:"badge,omitempty"`
}

// HomeStatus — почему на «Главной» пусто (и что с этим делать).
type HomeStatus struct {
	TorrServer string   `json:"torrserver"` // ok | degraded | down | unknown
	FileRoots  []string `json:"fileRoots"`
	Sources    int      `json:"sources"` // файлов в каталоге (media_source type=file)
	Catalog    bool     `json:"catalog"` // каталог (Sprint 4)
	Hints      []string `json:"hints,omitempty"`
}
