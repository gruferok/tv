package store

import "time"

// MediaItem — запись каталога (фильм или эпизод сериала).
type MediaItem struct {
	ID            string
	Kind          string // movie | episode
	Title         string
	OrigTitle     string
	Year          int
	TMDBID        int
	IMDBID        string
	Overview      string
	PosterLocal   string
	BackdropLocal string
	DurationSec   int
	Rating        float64
	GenresJSON    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// MediaSource — источник воспроизведения: файл на диске или файл внутри раздачи.
type MediaSource struct {
	ID              string
	MediaItemID     string
	Type            string // file | torrent
	Path            string
	Size            int64
	MTime           time.Time
	TorrentHash     string
	FileIndex       int
	Container       string
	VCodec          string
	ACodec          string
	Width           int
	Height          int
	BitrateKbps     int
	AudioTracksJSON string
	SubTracksJSON   string
	HDR             string
	Missing         bool
}

// Torrent — раздача в TorrServer, отражённая в нашей БД.
type Torrent struct {
	Hash         string
	Magnet       string
	Title        string
	SavePath     string
	AddedAt      time.Time
	LastSeen     time.Time
	State        string
	Progress     float64
	DownBPS      int64
	UpBPS        int64
	Seeds        int
	Peers        int
	SelectedFile int
	Quality      string
}

// Playback — сессия просмотра (история для «Продолжить»).
type Playback struct {
	ID            string
	MediaItemID   string
	MediaSourceID string
	Session       string
	Mode          string
	StartedAt     time.Time
	/* EndedAt — nil, пока сессия открыта. Указатель, а не time.Time: нулевое
	   время в JSON с omitempty всё равно сериализуется («0001-01-01…»), и
	   клиент считал открытую сессию закрытой (ревью 2026-10-29, C17). */
	EndedAt       *time.Time
	PositionSec   float64
	DurationSec   float64
	DroppedFrames int
	ErrorsJSON    string
}

// Subtitle — дорожка субтитров, привязанная к источнику.
type Subtitle struct {
	ID            string
	MediaSourceID string
	Lang          string
	Title         string
	Source        string // file | embedded | opensubtitles
	Format        string // srt | ass | vtt
	Path          string
	VTTPath       string
	IsDefault     bool
}

// NetRuleLog — одна запись журнала политики (кто/куда/каким правилом/через что).
type NetRuleLog struct {
	ID       int64
	TS       time.Time
	ClientIP string
	Domain   string
	Dst      string
	Port     int
	Protocol string
	RuleID   string
	GroupID  string
	Outbound string
	Bytes    int64
}

// NetEvent — событие сетевого контура (рестарт ядра, срабатывание kill-switch).
type NetEvent struct {
	ID          int64
	TS          time.Time
	Kind        string
	Message     string
	DetailsJSON string
}

// JobRecord — запись фоновой задачи (состояние переживает перезапуск orc).
type JobRecord struct {
	ID         string
	Kind       string
	State      string // queued | running | done | failed | cancelled
	Progress   float64
	Message    string
	StartedAt  time.Time
	FinishedAt time.Time
	ResultJSON string
}

// ProgressItem — элемент батча прогресса (POST /api/v1/progress).
type ProgressItem struct {
	Session     string
	PositionSec float64
	DurationSec float64
	State       string
}
