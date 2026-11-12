// Package torrent — адаптер к TorrServer (docs/06 §7).
//
// Все обращения — только на 127.0.0.1:8090 (наружу TorrServer не виден), обязательно с basic-auth.
// Маршруты взяты из исходников TorrServer (сверено в ревью, A12):
//
//	POST /torrents            — действия list/get/add/rem/drop (JSON-тело)
//	POST /torrent/upload      — загрузка .torrent-файла
//	GET  /play/<hash>/<id>    — прямая потоковая отдача файла (Range; качает по мере чтения)
//	GET  /stream?link=<hash>&index=<id>&preload — настоящий preload кусков в кэш мотора
//	GET  /ffp/<hash>/<id>     — ffprobe по файлу раздачи (статус — GET /ffp/status)
//	GET  /gst/<hash>/master.m3u8, video.m3u8, seg/*, subs/*, heartbeat
//	GET/POST /gst/settings, /settings, /storage/settings
//	POST /cache               — очистка кэша кусков
//	POST /viewed              — отметка «просмотрено»
//	GET  /echo                — health
//
// ФОРМЫ ОТВЕТОВ сверены с исходниками YouROK/TorrServer (master, ревью
// 25.10.2026 — docs/specs/review-2026-10-25-full.md):
//   - action=list отвечает ГОЛЫМ МАССИВОМ статусов `[...]`
//     (server/web/api/torrents.go: listTorrents → c.JSON(200, stats));
//   - action=get и action=add отвечают ОДНИМ ОБЪЕКТОМ статуса `{...}`,
//     а НЕ обёрткой {"torrents":[...]} (getTorrent/addTorrent → c.JSON(200, st));
//     отсутствующая раздача в get — HTTP 404 без тела;
//   - POST /torrent/upload отвечает одним объектом статуса (нескольким файлам —
//     массивом); поля "err" в ответе нет, ошибки — HTTP-статусом;
//   - статус (server/torr/state/state.go, TorrentStatus): скорости —
//     download_speed/upload_speed ЧИСЛА с плавающей точкой (байт/с), сиды —
//     connected_seeders, пиры — total_peers/active_peers, поля progress НЕТ
//     (прогресс считается как loaded_size/torrent_size). Нулевые поля
//     опускаются (omitempty), поэтому у неактивной раздачи ключей скоростей в
//     JSON просто нет.
//   - поднятие раздачи из БД асинхронно: GetTorrent для stat=5 СРАЗУ отдаёт
//     статус из БД (нули) и только в фоне создаёт раздачу в моторе
//     (server/torr/apihelper.go) — настоящие скорости видны со следующего опроса;
//   - мотор ВЫГРУЖАЕТ раздачу из памяти по TorrentDisconnectTimeout (по
//     умолчанию и при ноле — 30 с; server/settings/btsets.go): раздача без
//     читателей, которую никто не «трогает», снова становится stat=5 с нулями.
//     Поэтому живой список (activate) касается КАЖДОЙ раздачи через Get не
//     реже listActivateMinInterval — GetTorrent сдвигает срок отключения;
//   - поднятая, но не читаемая раздача ничего НЕ качает: куски тянут только
//     читатель (/play, /stream) и preload. Настоящий preload запускается
//     запросом /stream?link=<hash>&index=<id>&preload (server/web/api/stream.go →
//     torr.Preload): он качает PreloadCache% кэша мотора и держит раздачу
//     живой, пока идёт. Объём управляется настройками самого TorrServer.
//
// Контракт завернут в интерфейс Engine: при смене торрент-мотора меняется только этот пакет.
package torrent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"orc/internal/config"
	"orc/internal/log"
)

// ErrNotFound — раздача/файл отсутствуют.
var ErrNotFound = errors.New("раздача не найдена")

// ErrNotReady — метаданные ещё не получены (нет пиров) — API отдаёт 424 SOURCE_NOT_READY.
var ErrNotReady = errors.New("раздача ещё не готова")

// ErrInvalidMagnet — magnet-ссылка не содержит валидного btih (40 hex / 32 Base32) или btmh.
var ErrInvalidMagnet = errors.New("некорректная magnet-ссылка: ожидается валидный xt=urn:btih (40 hex или 32 Base32)")

// ErrResponseTooLarge — ответ TorrServer превысил защитный потолок 32 МБ.
var ErrResponseTooLarge = errors.New("torrserver: ответ превышает лимит 32 МБ")

// statInDB — статус TorrServer «Torrent in db»: раздача есть в БД, но мотор её
// не загрузил (list отдаёт нули по скоростям/сидам). См. activate.
const statInDB = 5

const (
	// listActivateWorkers — сколько раздач трогаем через Get одновременно.
	listActivateWorkers = 4
	// listActivateTimeout — общий бюджет на добор статусов в одном List.
	listActivateTimeout = 3 * time.Second
	// listActivateMinInterval — минимальный интервал между Get одной раздачи
	// из живого списка. ОБЯЗАН быть заметно меньше TorrentDisconnectTimeout
	// мотора (по умолчанию 30 с): иначе раздача без читателей успевает
	// выгрузиться из памяти между касаниями, и «Загрузки» вечно показывают
	// stat=5 и нули — это был корень полевого бага «скорость не
	// показывается и не увеличивается» (полевой разбор 25.10.2026,
	// docs/specs/review-2026-10-25-live-downloads.md). Панель и ТВ
	// опрашивают список раз в 3 с, значит касание уходит раз в ~6 с.
	listActivateMinInterval = 5 * time.Second
	// maxConcurrentPreloads — не более 3 фоновых прогревов кэша одновременно (C19).
	maxConcurrentPreloads = 3
	// maxTorrServerBody — потолок чтения JSON/плейлиста из TorrServer в память (C20).
	maxTorrServerBody = 32 << 20
)

// ErrNotRunning — TorrServer не слушает свой порт (запущен ли вообще?).
//
// Отдельная ошибка нужна ради человека: раньше API отдавал сырое
// «dial tcp 127.0.0.1:8090: connectex: No connection could be made…» (код INTERNAL),
// и на экране ТВ это выглядело как непонятный сбой приложения, а не как
// «на ПК не запущена служба torrserver».
var ErrNotRunning = errors.New("TorrServer не запущен на ПК (127.0.0.1:8090 не отвечает)")

// FileInfo — файл внутри раздачи (после сопоставления с метаданными).
type FileInfo struct {
	ID          int    `json:"id"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	VCodec      string `json:"vcodec,omitempty"`
	ACodec      string `json:"acodec,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	BitrateKbps int    `json:"bitrateKbps,omitempty"`
	DurationSec int    `json:"durationSec,omitempty"`
	/* HDR — динамический диапазон из ffprobe (hdr10/hlg). Без него resolver
	   не знает, что поток HDR, и отдаёт его на SDR-панель как есть
	   (ревью 2026-10-29, C14). */
	HDR                string               `json:"hdr,omitempty"`
	Profile            string               `json:"profile,omitempty"`
	PixFmt             string               `json:"pixFmt,omitempty"`
	Level              int                  `json:"level,omitempty"`
	CodecTag           string               `json:"codecTag,omitempty"`
	DVProfile          int                  `json:"dvProfile,omitempty"`
	DVBLSignalCompatID int                  `json:"dvBlSignalCompatId,omitempty"`
	Subtitles          []SubtitleStreamInfo `json:"subtitles,omitempty"`
}

// SubtitleStreamInfo — метаданные текстовой дорожки субтитров из ffprobe (P-26).
type SubtitleStreamInfo struct {
	StreamIndex int    `json:"streamIndex"`
	Codec       string `json:"codec"`
	Lang        string `json:"lang,omitempty"`
	Title       string `json:"title,omitempty"`
	Default     bool   `json:"default,omitempty"`
	Forced      bool   `json:"forced,omitempty"`
}

// Info — состояние раздачи.
type Info struct {
	Hash     string  `json:"hash"`
	Title    string  `json:"title"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	DownBPS  int64   `json:"downBps"`
	UpBPS    int64   `json:"upBps"`
	Seeds    int     `json:"seeds"`
	Peers    int     `json:"peers"`
	Bytes    int64   `json:"bytes"`
	// Stat — числовой статус TorrServer (stat), InDB — раздача лежит только в БД
	// и не загружена в мотор (stat 5, «Torrent in db»).
	//
	// Зачем это в контракте: у такой раздачи list отдаёт downBps=0, seeds=0, peers=0,
	// и в панели она выглядит «мёртвой», хотя дело не в раздаче, а в том, что мотор
	// её ещё не поднял (issue 1 прогона 2026-10-25). Клиенту нужно уметь показать
	// «в базе, не запущена» вместо нулей.
	Stat  int        `json:"stat"`
	InDB  bool       `json:"inDb"`
	Files []FileInfo `json:"files,omitempty"`
}

// Engine — контракт торрент-мотора (реализуется TorrServer-клиентом).
type Engine interface {
	Add(ctx context.Context, magnet, title string, saveToDB bool) (Info, error)
	AddFile(ctx context.Context, name string, data []byte) (Info, error)
	List(ctx context.Context) ([]Info, error)
	Get(ctx context.Context, hash string) (Info, error)
	Files(ctx context.Context, hash string) ([]FileInfo, error)
	ProbeFile(ctx context.Context, hash string, fileID int) (FileInfo, error)
	Remove(ctx context.Context, hash string, dropCache bool) error
	Preload(ctx context.Context, hash string, fileID int, seconds int) error
	PlaylistURL(hash string, fileID int) string
	Heartbeat(ctx context.Context, hash string) error
	Health(ctx context.Context) error
	Stats(ctx context.Context) (Stats, error)
	// FetchRaw отдаёт сырое содержимое пути TorrServer (использует HLS-прокси:
	// /gst/<hash>/video.m3u8, /gst/<hash>/seg/..., субтитры).
	FetchRaw(ctx context.Context, path string) ([]byte, error)
	// StreamFile открывает прямую потоковую отдачу файла раздачи
	// (/play/<hash>/<id>) с пробросом заголовков Range/If-Range из header.
	// Тело ответа закрывает вызывающий. Это путь «смотреть, пока качается»
	// для режима direct: работает на штатном TorrServer без GST.
	StreamFile(ctx context.Context, hash string, fileID int, header http.Header) (*http.Response, error)
}

// Stats — агрегат для /health и экрана «Загрузки».
type Stats struct {
	Torrents  int   `json:"torrents"`
	Active    int   `json:"active"`
	DownBPS   int64 `json:"downBps"`
	UpBPS     int64 `json:"upBps"`
	CacheUsed int64 `json:"cacheUsedBytes"`
}

// Client — HTTP-клиент TorrServer.
type Client struct {
	base string
	user string
	pass string
	hc   *http.Client
	// streamHC — клиент без суммарного таймаута: потоковая отдача фильма и
	// preload живут минутами-часами, общий Timeout=20с их обрубал бы.
	streamHC *http.Client
	lg       *log.Logger

	mu     sync.RWMutex
	lastOK time.Time
	fails  int

	// actLast — когда последний раз касались раздачи через Get из живого
	// списка (дроссель listActivateMinInterval, см. activate).
	actMu   sync.Mutex
	actLast map[string]time.Time

	// preloads — идущие сейчас preload'ы («hash|fileID»): повторный вызов
	// Preload для того же файла не должен плодить второй читатель мотора.
	preloadMu  sync.Mutex
	preloads   map[string]bool
	preloadSem chan struct{}
}

// New создаёт клиент. Адрес обязан быть loopback (проверяем — это часть контура безопасности).
func New(cfg config.TorrServer, lg *log.Logger) (*Client, error) {
	addr := cfg.Addr
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("torrent: некорректный addrs %q: %w", addr, err)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, fmt.Errorf("torrent: TorrServer должен слушать loopback, а не %q (docs/06 §7)", host)
	}
	tr := &http.Transport{
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		base: "http://" + addr,
		user: cfg.User,
		pass: cfg.Pass,
		hc: &http.Client{
			Timeout:   20 * time.Second,
			Transport: tr,
		},
		streamHC:   &http.Client{Transport: tr},
		lg:         lg,
		actLast:    make(map[string]time.Time),
		preloads:   make(map[string]bool),
		preloadSem: make(chan struct{}, maxConcurrentPreloads),
	}, nil
}

// Base возвращает базовый URL (для диагностики).
func (c *Client) Base() string { return c.base }

type torrentsRequest struct {
	Action   string `json:"action"`
	Hash     string `json:"hash,omitempty"`
	Link     string `json:"link,omitempty"`
	Title    string `json:"title,omitempty"`
	SaveToDB bool   `json:"save_to_db,omitempty"`
	FileID   int    `json:"file_id,omitempty"`
}

// tsTorrent — статус раздачи в ответе TorrServer (state.TorrentStatus, только
// нужные поля). Теги и типы сверены с исходниками (см. шапку пакета): скорости —
// float64 байт/с, сиды — connected_seeders, поля progress у TorrServer нет.
//
// Прошлая версия структуры ждала `download_speed` объектом {down,up}, `seeders`
// и `progress`: против настоящего TorrServer разбор падал на типе числа
// (UnmarshalTypeError — весь список превращался в ошибку API), а сиды и
// прогресс навсегда оставались нулями. Мок в тестах повторял ошибочную форму,
// поэтому дефект не ловился (ревью 25.10.2026).
type tsTorrent struct {
	Hash             string  `json:"hash"`
	Title            string  `json:"title"`
	Name             string  `json:"name"`
	State            string  `json:"stat_string"`
	Stat             int     `json:"stat"`
	DownloadSpeed    float64 `json:"download_speed"`
	UploadSpeed      float64 `json:"upload_speed"`
	ConnectedSeeders int     `json:"connected_seeders"`
	ActivePeers      int     `json:"active_peers"`
	TotalPeers       int     `json:"total_peers"`
	LoadedSize       int64   `json:"loaded_size"`
	TorrentSize      int64   `json:"torrent_size"`
	FileStats        []struct {
		ID   int    `json:"id"`
		Path string `json:"path"`
		Size int64  `json:"length"`
	} `json:"file_stats"`
}

// tsEnvelope — обёртка {"torrents":[...]} старых/форкнутых сборок. Настоящий
// TorrServer так не отвечает, но форма поддерживается как запасная.
type tsEnvelope struct {
	Torrents []tsTorrent `json:"torrents"`
}

// parseTorrentList разбирает ответ со списком раздач во всех встречавшихся
// формах: голый массив (настоящий TorrServer, action=list), обёртка
// {"torrents":[...]} и одиночный объект (upload одного файла).
func parseTorrentList(raw []byte) ([]tsTorrent, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	switch trimmed[0] {
	case '[':
		var list []tsTorrent
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("torrserver: не удалось разобрать список раздач: %w", err)
		}
		return list, nil
	case '{':
		var env tsEnvelope
		if err := json.Unmarshal(trimmed, &env); err == nil && env.Torrents != nil {
			return env.Torrents, nil
		}
		var one tsTorrent
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return nil, fmt.Errorf("torrserver: не удалось разобрать список раздач: %w", err)
		}
		if one.Hash == "" && one.Title == "" && one.Name == "" {
			return nil, nil
		}
		return []tsTorrent{one}, nil
	}
	return nil, fmt.Errorf("torrserver: неожиданная форма ответа со списком раздач")
}

// parseTorrentSingle разбирает ответ с одной раздачей (action=get/add, upload):
// настоящий TorrServer отдаёт голый объект статуса. ok=false — раздачи в
// ответе нет (пустое тело/пустой объект).
func parseTorrentSingle(raw []byte) (tsTorrent, bool, error) {
	list, err := parseTorrentList(raw)
	if err != nil {
		return tsTorrent{}, false, err
	}
	if len(list) == 0 {
		return tsTorrent{}, false, nil
	}
	return list[0], true, nil
}

// Add добавляет magnet-ссылку и ждёт метаданные (поллинг с backoff до 30 с, docs/06 §7).
//
// Ответ action=add — один объект статуса (метаданных в нём может ещё не быть:
// TorrServer получает их асинхронно), поэтому хэш берём из magnet или из
// ответа, а файлы дожидаемся поллингом Get. Раньше ответ add выбрасывался, а
// при пустом хэше возвращалась ПЕРВАЯ ПОПАВШАЯСЯ раздача из списка — чужая.
func (c *Client) Add(ctx context.Context, magnet, title string, saveToDB bool) (Info, error) {
	if err := ValidateMagnet(magnet); err != nil {
		return Info{}, err
	}
	req := torrentsRequest{Action: "add", Link: magnet, Title: title, SaveToDB: saveToDB}
	raw, err := c.do(ctx, http.MethodPost, "/torrents", req, nil)
	if err != nil {
		return Info{}, err
	}
	hash := hashFromMagnet(magnet)
	if added, ok, perr := parseTorrentSingle(raw); perr == nil && ok {
		info := convertInfo(added)
		if hash == "" {
			hash = strings.ToLower(info.Hash)
		}
		if len(info.Files) > 0 {
			return info, nil
		}
	}
	if hash == "" {
		return Info{}, ErrNotReady
	}
	return c.waitMeta(ctx, hash)
}

// AddFile загружает .torrent-файл (POST /torrent/upload, multipart).
func (c *Client) AddFile(ctx context.Context, name string, data []byte) (Info, error) {
	var buf bytes.Buffer
	boundary := "orcTorrentBoundary"
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"file\"; filename=\"" + name + "\"\r\n")
	buf.WriteString("Content-Type: application/x-bittorrent\r\n\r\n")
	buf.Write(data)
	buf.WriteString("\r\n--" + boundary + "--\r\n")

	req, err := c.newRequest(ctx, http.MethodPost, "/torrent/upload", &buf)
	if err != nil {
		return Info{}, err
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	raw, err := c.exec(req)
	if err != nil {
		return Info{}, err
	}
	// Ответ upload — объект статуса раздачи (поля "err" у TorrServer нет,
	// ошибки приходят HTTP-статусом и уже превращены exec в error выше).
	uploaded, ok, err := parseTorrentSingle(raw)
	if err != nil {
		return Info{}, fmt.Errorf("torrserver: не удалось разобрать ответ загрузки .torrent: %w", err)
	}
	if !ok || uploaded.Hash == "" {
		return Info{}, ErrNotReady
	}
	if info := convertInfo(uploaded); len(info.Files) > 0 {
		return info, nil
	}
	return c.waitMeta(ctx, strings.ToLower(uploaded.Hash))
}

// waitMeta ждёт, пока у раздачи появятся файлы (метаданные получены мотором):
// поллинг Get с backoff до 30 с, дальше — ErrNotReady (клиент опросит позже).
func (c *Client) waitMeta(ctx context.Context, hash string) (Info, error) {
	deadline := time.Now().Add(30 * time.Second)
	backoff := 500 * time.Millisecond
	for {
		if info, err := c.Get(ctx, hash); err == nil && len(info.Files) > 0 {
			return info, nil
		}
		if time.Now().After(deadline) {
			return Info{Hash: hash}, ErrNotReady
		}
		select {
		case <-ctx.Done():
			return Info{}, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 4*time.Second {
			backoff *= 2
		}
	}
}

// List возвращает все раздачи с состоянием.
//
// Особенность TorrServer (issue 1 прогона 2026-10-25, сверено с исходниками):
// раздача, сохранённая с save_to_db=true, но не поднятая в памяти мотора,
// приходит с stat=5 («Torrent in db») и нулями по скоростям/сидам/пирам. Нули
// врут: это не «раздача мертва», а «мотор её не загрузил». Такой элемент
// просим поднять запросом action=get: GetTorrent в фоне создаёт раздачу в
// моторе, и СО СЛЕДУЮЩЕГО опроса list отдаёт настоящие скорости, сиды и пиры
// (первый get асинхронен и сам ещё отвечает статусом из БД — поэтому в этом
// ответе честно оставляем InDB=true). Поднятые раздачи тем же Get удерживаем
// в памяти (мотор выгружает нечитаемые за TorrentDisconnectTimeout=30 с).
// Ошибка добора не портит список.
func (c *Client) List(ctx context.Context) ([]Info, error) {
	return c.list(ctx, true)
}

// list — общая часть List/Stats. activate=false нужен там, где важна скорость,
// а не полнота: /health и агрегаты не должны ждать добора статусов из БД.
func (c *Client) list(ctx context.Context, activate bool) ([]Info, error) {
	raw, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "list"}, nil)
	if err != nil {
		return nil, err
	}
	torrents, err := parseTorrentList(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(torrents))
	for _, t := range torrents {
		out = append(out, convertInfo(t))
	}
	if activate && len(out) > 0 {
		// Касаемся КАЖДОЙ раздачи, а не только stat=5: поднятая в прошлый
		// опрос раздача без читателей выгрузится по TorrentDisconnectTimeout
		// (30 с) и снова станет нулями из БД. Пока «Загрузки» открыты, мотор
		// обязан держать раздачи живыми — это и даёт ненулевые пиры/сиды.
		pending := make([]int, 0, len(out))
		for i := range out {
			pending = append(pending, i)
		}
		c.activate(ctx, out, pending)
	}
	return out, nil
}

// activate касается раздач через Get: лежащие только в БД (stat=5) это
// поднимает в мотор, уже поднятым — продлевает жизнь в памяти
// (TorrentDisconnectTimeout мотора по умолчанию 30 с, см. шапку пакета).
//
// Ограничения выбраны так, чтобы «Загрузки» не ждали мотор:
//   - не больше listActivateWorkers запросов одновременно;
//   - общий бюджет listActivateTimeout на весь добор (панель опрашивает список
//     раз в несколько секунд, зависать на нём нельзя);
//   - одну раздачу касаемся не чаще listActivateMinInterval (5 с — заметно
//     реже опроса в 3 с и заметно чаще отключения за 30 с);
//   - ошибка отдельной раздачи не влияет на остальные.
//
// Если get вернул раздачу в работе (stat != 5) — подменяем элемент его
// числами; если мотор только начал подъём и статус по-прежнему «в базе»
// (или раздача успела выгрузиться между list и get) — оставляем снимок из
// list: интерфейс пишет «в базе», а не нули, и следующий опрос покажет
// поднятую раздачу.
func (c *Client) activate(ctx context.Context, list []Info, idx []int) {
	actCtx, cancel := context.WithTimeout(ctx, listActivateTimeout)
	defer cancel()

	sem := make(chan struct{}, listActivateWorkers)
	var wg sync.WaitGroup
	for _, i := range idx {
		if list[i].Hash == "" || !c.shouldActivate(list[i].Hash) {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-actCtx.Done():
				return
			}
			defer func() { <-sem }()
			info, err := c.Get(actCtx, list[i].Hash)
			if err != nil {
				// Оставляем как есть: InDB=true уже проставлен, интерфейс объяснит.
				if c.lg != nil && !errors.Is(err, ErrNotFound) {
					c.lg.Debug("не удалось поднять раздачу из БД TorrServer",
						"hash", list[i].Hash, "err", err.Error())
				}
				return
			}
			if info.InDB {
				// Мотор принял запрос, но раздача ещё поднимается: честный
				// статус «в базе» важнее нулей из ответа get.
				return
			}
			if info.Hash == "" {
				info.Hash = list[i].Hash
			}
			if info.Title == "" {
				info.Title = list[i].Title
			}
			list[i] = info
		}(i)
	}
	wg.Wait()
}

// shouldActivate — дроссель касаний: не чаще одного Get в
// listActivateMinInterval на хэш. Старые записи вычищаются, чтобы карта не
// росла вместе с историей раздач.
func (c *Client) shouldActivate(hash string) bool {
	key := strings.ToLower(hash)
	now := time.Now()
	c.actMu.Lock()
	defer c.actMu.Unlock()
	if c.actLast == nil {
		c.actLast = make(map[string]time.Time)
	}
	for h, at := range c.actLast {
		if now.Sub(at) > 10*listActivateMinInterval {
			delete(c.actLast, h)
		}
	}
	if last, seen := c.actLast[key]; seen && now.Sub(last) < listActivateMinInterval {
		return false
	}
	c.actLast[key] = now
	return true
}

// Get возвращает раздачу по хэшу. Настоящий TorrServer отвечает одним
// объектом статуса, а для неизвестного хэша — HTTP 404 (exec превращает его
// в ErrNotFound). Побочный эффект у мотора: раздача «только в БД» этим
// запросом начинает подниматься в память (асинхронно).
func (c *Client) Get(ctx context.Context, hash string) (Info, error) {
	raw, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "get", Hash: hash}, nil)
	if err != nil {
		return Info{}, err
	}
	t, ok, err := parseTorrentSingle(raw)
	if err != nil {
		return Info{}, err
	}
	if !ok {
		return Info{}, ErrNotFound
	}
	if t.Hash != "" && !strings.EqualFold(t.Hash, hash) {
		// Форкнутая сборка вернула список вместо одной раздачи — ищем свою.
		list, lerr := parseTorrentList(raw)
		if lerr != nil {
			return Info{}, lerr
		}
		for _, cand := range list {
			if strings.EqualFold(cand.Hash, hash) {
				return convertInfo(cand), nil
			}
		}
		return Info{}, ErrNotFound
	}
	info := convertInfo(t)
	if info.Hash == "" {
		info.Hash = strings.ToLower(hash)
	}
	return info, nil
}

// Files возвращает список файлов раздачи (без ffprobe: только имена и размеры).
func (c *Client) Files(ctx context.Context, hash string) ([]FileInfo, error) {
	info, err := c.Get(ctx, hash)
	if err != nil {
		return nil, err
	}
	if len(info.Files) == 0 {
		return nil, ErrNotReady
	}
	return info.Files, nil
}

// ProbeFile обогащает файл данными ffprobe: GET /ffp/<hash>/<id> (docs/06 §7).
func (c *Client) ProbeFile(ctx context.Context, hash string, fileID int) (FileInfo, error) {
	path := fmt.Sprintf("/ffp/%s/%d", hash, fileID)
	body, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return FileInfo{}, err
	}
	out, ok := ParseFFprobeJSON(body)
	out.ID = fileID
	if !ok {
		return FileInfo{ID: fileID}, nil // ffprobe не ответил — не критично, обогащение «лучшее усилие»
	}
	return out, nil
}

// ParseFFprobeJSON разбирает JSON-вывод ffprobe (TorrServer /ffp или локальный ffprobe),
// отсеивая вшитые обложки (attached_pic, mjpeg/png/…) и извлекая профиль, глубину цвета,
// уровень, Dolby Vision и HDR.
func ParseFFprobeJSON(body []byte) (FileInfo, bool) {
	type probeStream struct {
		Index          int    `json:"index"`
		CodecType      string `json:"codec_type"`
		CodecName      string `json:"codec_name"`
		CodecTagString string `json:"codec_tag_string"`
		Profile        string `json:"profile"`
		PixFmt         string `json:"pix_fmt"`
		Level          int    `json:"level"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		ColorTransfer  string `json:"color_transfer"`
		Disposition    struct {
			Default     int `json:"default"`
			Forced      int `json:"forced"`
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		Tags         map[string]string `json:"tags"`
		SideDataList []struct {
			SideDataType            string `json:"side_data_type"`
			DVProfile               int    `json:"dv_profile"`
			DVBLSignalCompatibility int    `json:"dv_bl_signal_compatibility_id"`
		} `json:"side_data_list"`
	}
	var probe struct {
		Streams []probeStream `json:"streams"`
		Format  struct {
			Duration string `json:"duration"`
			BitRate  string `json:"bit_rate"`
		} `json:"format"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return FileInfo{}, false
	}
	var out FileInfo
	var chosenVideo *probeStream
	var chosenAudio *probeStream
	for i := range probe.Streams {
		s := &probe.Streams[i]
		switch s.CodecType {
		case "video":
			// Вшитые обложки (attached_pic=1 или mjpeg/png/bmp/gif/webp/tiff)
			// идут в streams[] с codec_type="video": без отсева они маскировали
			// реальную видеодорожку фильма или уводили кодек в mjpeg.
			if s.Disposition.AttachedPic == 1 || isStillImageCodec(s.CodecName) {
				continue
			}
			if chosenVideo == nil {
				chosenVideo = s
			} else if chosenVideo.Disposition.Default != 1 && s.Disposition.Default == 1 {
				chosenVideo = s
			} else if chosenVideo.Disposition.Default == s.Disposition.Default &&
				s.Width*s.Height > chosenVideo.Width*chosenVideo.Height {
				chosenVideo = s
			}
		case "audio":
			if chosenAudio == nil || (chosenAudio.Disposition.Default != 1 && s.Disposition.Default == 1) {
				chosenAudio = s
			}
		case "subtitle":
			if !isTextSubtitleCodec(s.CodecName) {
				continue
			}
			idx := s.Index
			if idx == 0 && i > 0 {
				idx = i
			}
			out.Subtitles = append(out.Subtitles, SubtitleStreamInfo{
				StreamIndex: idx,
				Codec:       strings.ToLower(strings.TrimSpace(s.CodecName)),
				Lang:        probeTagValue(s.Tags, "language"),
				Title:       probeTagValue(s.Tags, "title"),
				Default:     s.Disposition.Default == 1,
				Forced:      s.Disposition.Forced == 1,
			})
		}
	}
	if chosenVideo != nil {
		out.VCodec = chosenVideo.CodecName
		out.Width = chosenVideo.Width
		out.Height = chosenVideo.Height
		out.Profile = chosenVideo.Profile
		out.PixFmt = chosenVideo.PixFmt
		out.Level = chosenVideo.Level
		out.CodecTag = chosenVideo.CodecTagString
		out.HDR = hdrFromTransfer(chosenVideo.ColorTransfer)
		for _, sd := range chosenVideo.SideDataList {
			isDovi := strings.Contains(strings.ToLower(sd.SideDataType), "dovi")
			if isDovi || sd.DVProfile > 0 || sd.DVBLSignalCompatibility > 0 {
				if sd.DVProfile > 0 {
					out.DVProfile = sd.DVProfile
				}
				if sd.DVBLSignalCompatibility > 0 {
					out.DVBLSignalCompatID = sd.DVBLSignalCompatibility
				}
			}
		}
		// Dolby Vision с базовой совместимостью HDR10 (Profile 7/8, BL compat 1 или 2):
		// даже если color_transfer пуст в контейнере, базовый слой HDR10 требует той же политики.
		if out.HDR == "" && (out.DVProfile == 7 || out.DVProfile == 8) &&
			(out.DVBLSignalCompatID == 1 || out.DVBLSignalCompatID == 2) {
			out.HDR = "hdr10"
		}
	}
	if chosenAudio != nil {
		out.ACodec = chosenAudio.CodecName
	}
	if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil {
		out.DurationSec = int(d)
	}
	if br, err := strconv.ParseInt(probe.Format.BitRate, 10, 64); err == nil {
		out.BitrateKbps = int(br / 1000)
	}
	return out, true
}

func isStillImageCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "mjpeg", "png", "bmp", "gif", "webp", "tiff":
		return true
	}
	return false
}

func isTextSubtitleCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "subrip", "srt", "ass", "ssa", "webvtt", "vtt", "mov_text", "text", "utf8":
		return true
	}
	return false
}

func probeTagValue(tags map[string]string, key string) string {
	if len(tags) == 0 {
		return ""
	}
	if v, ok := tags[key]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// hdrFromTransfer переводит color_transfer ffprobe в метку HDR.
// smpte2084 — PQ (HDR10), arib-std-b67 — HLG; всё остальное (bt709, smpte170m…)
// обычный SDR. Пустая строка вместо «unknown»: старый ffprobe поля не отдаёт, и
// выдумывать HDR по отсутствию данных нельзя.
func hdrFromTransfer(transfer string) string {
	switch strings.ToLower(strings.TrimSpace(transfer)) {
	case "smpte2084":
		return "hdr10"
	case "arib-std-b67":
		return "hlg"
	}
	return ""
}

// Remove удаляет раздачу из TorrServer (action=rem).
//
// ВАЖНО (сверено с исходниками, ревью 25.10.2026): action=drop только
// ВЫГРУЖАЕТ раздачу из памяти мотора (torr.DropTorrent) — сохранённая в БД
// раздача тут же возвращается в list со stat=5, и «удаление» в панели
// выглядело как «нажал — ничего не произошло». Настоящее удаление —
// action=rem (torr.RemTorrent): убирает раздачу из мотора, из БД и удаляет
// файлы кэша на диске, если TorrServer работает с UseDisk. Поэтому rem
// используется всегда; dropCache оставлен в сигнатуре интерфейса и влияет
// только на предварительное закрытие GStreamer-сессий.
func (c *Client) Remove(ctx context.Context, hash string, dropCache bool) error {
	if dropCache {
		// /gst/remove закрывает GStreamer-сессию раздачи, иначе файлы кэша могут быть заняты.
		// Хеш обязателен: мотор (YouROK/TorrServer, server/gstreamer/handlers.go)
		// без него отвечает 400 ErrInvalidIdentifier — запрос без хеша был
		// бесполезным, а сессия оставалась жить (ревью 5 #13, rev/2.md X-17).
		// С хешем мотор снимает только сессию этой раздачи.
		_, _ = c.do(ctx, http.MethodGet, "/gst/remove?hash="+url.QueryEscape(hash), nil, nil)
	}
	_, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "rem", Hash: hash}, nil)
	return err
}

// Preload поднимает раздачу в моторе и реально «подкачивает» начало файла.
//
// Порядок важен: сначала action=get — для раздачи «только в БД» именно он
// запускает подъём в память (см. Get) и отдаёт список файлов. Затем в фоне
// уходит настоящий preload мотора /stream?...&preload (см. startPreload):
// одного get мало — поднятая, но не читаемая раздача куски не тянет, и на
// стенде «Загрузки» после preload по-прежнему показывали нули (полевой
// разбор 25.10.2026). seconds — историческое пожелание вызывающих: объём
// preload'а определяет сам TorrServer (CacheSize × PreloadCache%), запроса
// с явной длительностью у мотора нет.
func (c *Client) Preload(ctx context.Context, hash string, fileID, seconds int) error {
	if seconds <= 0 {
		seconds = 60
	}
	info, err := c.Get(ctx, hash)
	if err != nil {
		return err
	}
	if fileID <= 0 {
		// Файл не выбран — греем самый крупный (обычно это и есть фильм).
		var bestSize int64
		for _, f := range info.Files {
			if f.ID > 0 && f.Size >= bestSize {
				bestSize = f.Size
				fileID = f.ID
			}
		}
	}
	if fileID <= 0 {
		// Метаданных ещё нет (раздача «только в БД» или magnet ещё собирает
		// метаданные): Get выше уже попросил мотор поднять раздачу, а прогрев
		// догонит её в фоне (preloadWhenReady). Это НЕ ошибка: эндпоинт
		// preload по контракту отвечает 202 «поднимается и греется», и ТВ по
		// OK на раздаче «в базе» не должен получать 424 (контрольное ревью
		// 25.10.2026 — первая версия этого фикса возвращала ErrNotReady).
		key := strings.ToLower(hash) + "|0"
		if c.claimPreload(key) {
			go func() {
				defer c.releasePreload(key)
				c.preloadWhenReady(hash)
			}()
		}
		return nil
	}
	c.startPreload(hash, fileID)
	return nil
}

// preloadWhenReady дожидается метаданных раздачи в фоне и запускает прогрев
// крупнейшего файла. Общий бюджет — 5 минут: magnet на тихом рое может
// собирать метаданные дольше одного waitMeta (30 с), а без этого ожидания
// автопрогрев после добавления просто терялся, и раздача оставалась с
// нулевой скоростью до первого просмотра.
func (c *Client) preloadWhenReady(hash string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for {
		info, err := c.waitMeta(ctx, hash)
		if err == nil && len(info.Files) > 0 {
			fileID := 0
			var bestSize int64
			for _, f := range info.Files {
				if f.ID > 0 && f.Size >= bestSize {
					bestSize = f.Size
					fileID = f.ID
				}
			}
			if fileID > 0 {
				c.startPreload(hash, fileID)
			}
			return
		}
		if ctx.Err() != nil {
			if c.lg != nil {
				c.lg.Debug("preload: метаданные так и не появились, прогрев отложен до просмотра",
					"hash", hash)
			}
			return
		}
		// waitMeta упёрся в свои 30 с (ErrNotReady) — повторяем, пока жив
		// общий бюджет: раздача всё это время поднимается в моторе.
	}
}

// claimPreload занимает ключ идущего preload'а («hash|fileID», «hash|0» —
// ожидание метаданных). false — такой preload уже идёт, второй не нужен.
// Карта инициализируется лениво, как actLast в shouldActivate: клиент,
// собранный не через New, не должен падать на nil-map.
func (c *Client) claimPreload(key string) bool {
	c.preloadMu.Lock()
	defer c.preloadMu.Unlock()
	if c.preloads == nil {
		c.preloads = make(map[string]bool)
	}
	if c.preloads[key] {
		return false
	}
	c.preloads[key] = true
	return true
}

func (c *Client) releasePreload(key string) {
	c.preloadMu.Lock()
	delete(c.preloads, key)
	c.preloadMu.Unlock()
}

func (c *Client) ensurePreloadSem() chan struct{} {
	c.preloadMu.Lock()
	defer c.preloadMu.Unlock()
	if c.preloadSem == nil {
		c.preloadSem = make(chan struct{}, maxConcurrentPreloads)
	}
	return c.preloadSem
}

// startPreload запускает фоновый preload мотора: GET
// /stream?link=<hash>&index=<id>&preload. Именно этот запрос (а не get и
// не ffprobe) заставляет TorrServer КАЧАТЬ куски в кэш: хендлер stream с
// флагом preload вызывает torr.Preload, который читает начало файла,
// тянет пиров и продлевает раздаче жизнь, пока идёт (server/web/api/stream.go,
// server/torr/preload.go). Ответ приходит, когда кэш прогрет (минуты на
// медленном рое), поэтому запрос живёт в отдельной горутине с собственным
// контекстом и клиентом без суммарного таймаута. Дубли по «hash|fileID»
// не плодим: второй читатель мотору не нужен.
func (c *Client) startPreload(hash string, fileID int) {
	key := strings.ToLower(hash) + "|" + strconv.Itoa(fileID)
	if !c.claimPreload(key) {
		return
	}
	sem := c.ensurePreloadSem()

	go func() {
		defer c.releasePreload(key)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return
		}
		path := fmt.Sprintf("/stream?link=%s&index=%d&preload", url.QueryEscape(hash), fileID)
		req, err := c.newRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			if c.lg != nil {
				c.lg.Warn("preload: не собрался запрос", "hash", hash, "fileId", fileID, "err", err.Error())
			}
			return
		}
		if c.lg != nil {
			c.lg.Info("preload: грею кэш TorrServer", "hash", hash, "fileId", fileID)
		}
		resp, err := c.streamHC.Do(req)
		if err != nil {
			if c.lg != nil {
				c.lg.Warn("preload: запрос к TorrServer оборвался", "hash", hash, "fileId", fileID, "err", err.Error())
			}
			return
		}
		defer resp.Body.Close()
		read, readErr := io.Copy(io.Discard, resp.Body)
		if c.lg != nil {
			attrs := []any{"hash", hash, "fileId", fileID, "status", resp.StatusCode, "bytes", read}
			if readErr != nil {
				attrs = append(attrs, "err", readErr.Error())
			}
			if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices || readErr != nil {
				c.lg.Warn("preload: ошибка прогрева TorrServer", attrs...)
			} else {
				c.lg.Info("preload: прогрев TorrServer завершён", attrs...)
			}
		}
	}()
}

// StreamFile открывает потоковую отдачу файла раздачи: GET /play/<hash>/<id>
// с пробросом Range/If-Range. Хендлер TorrServer поднимает раздачу из БД
// сам (AddTorrent), ждёт метаданные и стримит куски по мере чтения —
// это и есть «смотреть, пока качается» на штатном моторе без GST.
// Тело закрывает вызывающий; клиент без суммарного таймаута.
func (c *Client) StreamFile(ctx context.Context, hash string, fileID int, header http.Header) (*http.Response, error) {
	if fileID <= 0 {
		return nil, fmt.Errorf("%w: не указан файл раздачи", ErrNotFound)
	}
	req, err := c.newRequest(ctx, http.MethodGet, fmt.Sprintf("/play/%s/%d", hash, fileID), nil)
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"Range", "If-Range"} {
		if v := header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	resp, err := c.streamHC.Do(req)
	if err != nil {
		if isConnRefused(err) {
			c.markFail(err)
			return nil, fmt.Errorf("%w: %v", ErrNotRunning, err)
		}
		return nil, fmt.Errorf("torrent: поток файла: %w", err)
	}
	c.markOK()
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 500 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		return nil, fmt.Errorf("torrent: TorrServer вернул %d на /play: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp, nil
}

// FetchRaw отдаёт содержимое произвольного пути TorrServer (используется HLS-прокси).
func (c *Client) FetchRaw(ctx context.Context, path string) ([]byte, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.do(ctx, http.MethodGet, path, nil, nil)
}

// PlaylistURL возвращает URL мастер-плейлиста TorrServer для файла раздачи.
// Дальше orc его переписывает на свои адреса (docs/06 §6).
func (c *Client) PlaylistURL(hash string, fileID int) string {
	return fmt.Sprintf("%s/gst/%s/master.m3u8?index=%d", c.base, hash, fileID)
}

// PlaylistURLRaw — то же, но с явным путём (video.m3u8/seg/*) — используется в HLS-прокси.
func (c *Client) PlaylistURLRaw(hash, file string) string {
	if file == "" {
		file = "master.m3u8"
	}
	return fmt.Sprintf("%s/gst/%s/%s", c.base, hash, url.PathEscape(file))
}

// Heartbeat продлевает жизнь раздачи (и GST-сессии, если сборка с GST).
//
// Главный эффект — Get: он сдвигает срок выгрузки раздачи из памяти
// (TorrentDisconnectTimeout, по умолчанию 30 с). Раньше здесь был только
// /gst/<hash>/heartbeat: на штатном TorrServer без GST-сессии это 404, и
// HLS.Start принимал её за «источник не готов» — фильм с торрента не
// стартовал вовсе (полевой разбор 25.10.2026). GST-heartbeat остался как
// «лучшее усилие»: его ошибка ничего не значит для прямого режима.
func (c *Client) Heartbeat(ctx context.Context, hash string) error {
	if _, err := c.Get(ctx, hash); err != nil {
		return err
	}
	_, _ = c.do(ctx, http.MethodGet, fmt.Sprintf("/gst/%s/heartbeat", hash), nil, nil)
	return nil
}

// Health проверяет /echo (используется watchdog'ом и /health).
func (c *Client) Health(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/echo", nil, nil)
	return err
}

// Stats агрегирует статистику для /health и экрана «Загрузки».
func (c *Client) Stats(ctx context.Context) (Stats, error) {
	list, err := c.list(ctx, false)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Torrents: len(list)}
	for _, t := range list {
		st.DownBPS += t.DownBPS
		st.UpBPS += t.UpBPS
		st.CacheUsed += t.Bytes
		if t.DownBPS > 0 || t.UpBPS > 0 {
			st.Active++
		}
	}
	return st, nil
}

// -------- внутреннее --------

// do выполняет запрос: при out != nil разбирает JSON в out, иначе возвращает сырое тело.
func (c *Client) do(ctx context.Context, method, path string, body any, out any) ([]byte, error) {
	var reader io.Reader
	jsonBody := false
	switch v := body.(type) {
	case nil:
	case io.Reader:
		reader = v
	default:
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader, jsonBody = bytes.NewReader(b), true
	}
	req, err := c.newRequest(ctx, method, path, reader)
	if err != nil {
		return nil, err
	}
	if jsonBody {
		req.Header.Set("Content-Type", "application/json")
	}
	raw, err := c.exec(req)
	if err != nil {
		return nil, err
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("torrserver: не удалось разобрать ответ: %w", err)
		}
	}
	return raw, nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	return req, nil
}

func (c *Client) exec(req *http.Request) ([]byte, error) {
	resp, err := c.hc.Do(req)
	if err != nil {
		c.markFail(err)
		if isConnRefused(err) {
			// Возвращаем и человеческий текст, и исходную ошибку: первая нужна
			// пользователю, вторая — логу и диагностике (docs/10 §8).
			return nil, fmt.Errorf("%w: %v", ErrNotRunning, err)
		}
		return nil, fmt.Errorf("torrserver недоступен: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrServerBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxTorrServerBody {
		return nil, ErrResponseTooLarge
	}
	if resp.StatusCode == http.StatusNotFound {
		return body, ErrNotFound
	}
	if resp.StatusCode >= 400 {
		c.markFail(fmt.Errorf("status %d", resp.StatusCode))
		return body, fmt.Errorf("torrserver вернул %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	c.markOK()
	return body, nil
}

// isConnRefused — «порт закрыт»: сравниваем и типизированную ошибку, и текст.
//
// Типизированная проверка (syscall.ECONNREFUSED) работает и на Windows
// (WSAECONNREFUSED), но текстовая страховка нужна для сборок, где ошибка пришла
// обёрнутой не тем типом: молча превратить «TorrServer не запущен» в INTERNAL дороже.
func isConnRefused(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "actively refused") ||
		strings.Contains(msg, "no connection could be made")
}

func (c *Client) markOK() {
	c.mu.Lock()
	c.lastOK = time.Now()
	c.fails = 0
	c.mu.Unlock()
}

func (c *Client) markFail(err error) {
	c.mu.Lock()
	c.fails++
	fails := c.fails
	c.mu.Unlock()
	if c.lg != nil && fails%3 == 0 {
		c.lg.Warn("TorrServer недоступен", "fails", fails, "err", err.Error())
	}
}

// Fails возвращает число подряд неудачных обращений (использует watchdog).
func (c *Client) Fails() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fails
}

// LastOK — время последнего успешного ответа.
func (c *Client) LastOK() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastOK
}

func convertInfo(t tsTorrent) Info {
	title := t.Title
	if title == "" {
		title = t.Name
	}
	info := Info{
		Hash: t.Hash, Title: title, State: t.State,
		DownBPS: int64(t.DownloadSpeed), UpBPS: int64(t.UploadSpeed),
		Seeds: t.ConnectedSeeders, Peers: max64Int(t.TotalPeers, t.ActivePeers),
		Bytes: t.LoadedSize,
		Stat:  t.Stat, InDB: t.Stat == statInDB,
	}
	// Поля progress у TorrServer нет: прогресс — доля загруженного размера.
	if t.TorrentSize > 0 && t.LoadedSize > 0 {
		info.Progress = float64(t.LoadedSize) / float64(t.TorrentSize)
		if info.Progress > 1 {
			info.Progress = 1
		}
	}
	if info.DownBPS < 0 {
		info.DownBPS = 0
	}
	if info.UpBPS < 0 {
		info.UpBPS = 0
	}
	for _, f := range t.FileStats {
		info.Files = append(info.Files, FileInfo{ID: f.ID, Path: f.Path, Size: f.Size})
	}
	return info
}

// ValidateMagnet проверяет magnet-ссылку: обязателен валидный xt=urn:btih
// (40 hex-символов или 32 символа Base32 RFC 4648) либо BitTorrent v2 xt=urn:btmh (C23).
func ValidateMagnet(magnet string) error {
	m := strings.TrimSpace(magnet)
	if !strings.HasPrefix(strings.ToLower(m), "magnet:") {
		return ErrInvalidMagnet
	}
	u, err := url.Parse(m)
	if err != nil {
		return ErrInvalidMagnet
	}
	xts := u.Query()["xt"]
	if len(xts) == 0 {
		return ErrInvalidMagnet
	}
	const btihPrefix = "urn:btih:"
	const btmhPrefix = "urn:btmh:"
	sawBTIH := false
	validBTMH := false
	for _, xt := range xts {
		low := strings.ToLower(strings.TrimSpace(xt))
		if strings.HasPrefix(low, btihPrefix) {
			sawBTIH = true
			val := strings.TrimSpace(xt[len(btihPrefix):])
			if !isValidBTIH(val) {
				return ErrInvalidMagnet
			}
		} else if strings.HasPrefix(low, btmhPrefix) {
			val := strings.TrimSpace(xt[len(btmhPrefix):])
			if len(val) >= 8 && isAllHex(val) {
				validBTMH = true
			}
		}
	}
	if !sawBTIH && !validBTMH {
		return ErrInvalidMagnet
	}
	return nil
}

func isValidBTIH(s string) bool {
	switch len(s) {
	case 40:
		return isAllHex(s)
	case 32:
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '2' && c <= '7')) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isAllHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// hashFromMagnet достаёт btih из magnet-ссылки (hex или base32 → приводим к hex-виду как есть).
// xt может быть несколько (гибридные v1+v2 magnet: btih и btmh) — нужен именно btih,
// а не первый попавшийся.
func hashFromMagnet(magnet string) string {
	u, err := url.Parse(magnet)
	if err != nil {
		return ""
	}
	const prefix = "urn:btih:"
	for _, xt := range u.Query()["xt"] {
		if strings.HasPrefix(strings.ToLower(xt), prefix) {
			return strings.ToLower(xt[len(prefix):])
		}
	}
	return ""
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func max64Int(a, b int) int {
	if a > b {
		return a
	}
	return b
}
