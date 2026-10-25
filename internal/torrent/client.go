// Package torrent — адаптер к TorrServer (docs/06 §7).
//
// Все обращения — только на 127.0.0.1:8090 (наружу TorrServer не виден), обязательно с basic-auth.
// Маршруты взяты из исходников TorrServer (сверено в ревью, A12):
//
//	POST /torrents            — действия list/get/add/rem/drop (JSON-тело)
//	POST /torrent/upload      — загрузка .torrent-файла
//	GET  /ffp/<hash>/<id>     — ffprobe по файлу раздачи (статус — GET /ffp/status)
//	GET  /gst/<hash>/master.m3u8, video.m3u8, seg/*, subs/*, heartbeat
//	GET/POST /gst/settings, /settings, /storage/settings
//	POST /cache               — очистка кэша кусков
//	POST /viewed              — отметка «просмотрено»
//	GET  /echo                — health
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

// statInDB — статус TorrServer «Torrent in db»: раздача есть в БД, но мотор её
// не загрузил (list отдаёт нули по скоростям/сидам). См. activate.
const statInDB = 5

const (
	// listActivateWorkers — сколько раздач поднимаем из БД одновременно.
	listActivateWorkers = 4
	// listActivateTimeout — общий бюджет на добор статусов в одном List.
	listActivateTimeout = 3 * time.Second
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
	ID        int    `json:"id"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	VCodec    string `json:"vcodec,omitempty"`
	ACodec    string `json:"acodec,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	BitrateKbps int  `json:"bitrateKbps,omitempty"`
	DurationSec int  `json:"durationSec,omitempty"`
}

// Info — состояние раздачи.
type Info struct {
	Hash     string     `json:"hash"`
	Title    string     `json:"title"`
	State    string     `json:"state"`
	Progress float64    `json:"progress"`
	DownBPS  int64      `json:"downBps"`
	UpBPS    int64      `json:"upBps"`
	Seeds    int        `json:"seeds"`
	Peers    int        `json:"peers"`
	Bytes    int64      `json:"bytes"`
	// Stat — числовой статус TorrServer (stat), InDB — раздача лежит только в БД
	// и не загружена в мотор (stat 5, «Torrent in db»).
	//
	// Зачем это в контракте: у такой раздачи list отдаёт downBps=0, seeds=0, peers=0,
	// и в панели она выглядит «мёртвой», хотя дело не в раздаче, а в том, что мотор
	// её ещё не поднял (issue 1 прогона 2026-10-25). Клиенту нужно уметь показать
	// «в базе, не запущена» вместо нулей.
	Stat     int        `json:"stat"`
	InDB     bool       `json:"inDb"`
	Files    []FileInfo `json:"files,omitempty"`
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
	lg   *log.Logger

	mu    sync.RWMutex
	lastOK time.Time
	fails int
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
	return &Client{
		base: "http://" + addr,
		user: cfg.User,
		pass: cfg.Pass,
		hc: &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        32,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		lg: lg,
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

// tsTorrent — элемент ответа TorrServer (только нужные поля).
type tsTorrent struct {
	Hash        string  `json:"hash"`
	Title       string  `json:"title"`
	State       string  `json:"stat_string"`
	Stat        int     `json:"stat"`
	Progress    float64 `json:"progress"`
	Speed       struct {
		Down int64 `json:"down"`
		Up   int64 `json:"up"`
	} `json:"download_speed"`
	UploadSpeed int64 `json:"upload_speed"`
	Seeders     int   `json:"seeders"`
	Leechers    int   `json:"leechers"`
	TotalPeers  int   `json:"total_peers"`
	LoadedSize  int64 `json:"loaded_size"`
	TorrentSize int64 `json:"torrent_size"`
	FileStats   []struct {
		ID   int    `json:"id"`
		Path string `json:"path"`
		Size int64  `json:"length"`
	} `json:"file_stats"`
	Files []struct {
		ID   int    `json:"id"`
		Path string `json:"path"`
		Size int64  `json:"length"`
	} `json:"files"`
}

type torrentsResponse struct {
	Torrents []tsTorrent `json:"torrents"`
	Err      string      `json:"err"`
}

func (r *torrentsResponse) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return json.Unmarshal(trimmed, &r.Torrents)
	}
	type alias torrentsResponse
	var a alias
	if err := json.Unmarshal(trimmed, &a); err != nil {
		return err
	}
	*r = torrentsResponse(a)
	return nil
}

// Add добавляет magnet-ссылку и ждёт метаданные (поллинг с backoff до 30 с, docs/06 §7).
func (c *Client) Add(ctx context.Context, magnet, title string, saveToDB bool) (Info, error) {
	if !strings.HasPrefix(magnet, "magnet:") {
		return Info{}, fmt.Errorf("ожидается magnet-ссылка")
	}
	req := torrentsRequest{Action: "add", Link: magnet, Title: title, SaveToDB: saveToDB}
	if _, err := c.do(ctx, http.MethodPost, "/torrents", req, nil); err != nil {
		return Info{}, err
	}
	hash := hashFromMagnet(magnet)
	if hash == "" {
		// Некоторые сборки TorrServer отвечают только списком — ищем новую раздачу по заголовку.
		list, err := c.List(ctx)
		if err != nil {
			return Info{}, err
		}
		for _, t := range list {
			if t.State != "" {
				return t, nil
			}
		}
		return Info{}, ErrNotReady
	}
	deadline := time.Now().Add(30 * time.Second)
	backoff := 500 * time.Millisecond
	for {
		info, err := c.Get(ctx, hash)
		if err == nil && len(info.Files) > 0 {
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
	var out struct {
		Hash string `json:"hash"`
		Err  string `json:"err"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Info{}, fmt.Errorf("torrserver: не удалось разобрать ответ загрузки .torrent: %w", err)
	}
	if out.Err != "" {
		return Info{}, errors.New(out.Err)
	}
	if out.Hash == "" {
		return Info{}, ErrNotReady
	}
	return c.waitMeta(ctx, out.Hash)
}

func (c *Client) waitMeta(ctx context.Context, hash string) (Info, error) {
	deadline := time.Now().Add(30 * time.Second)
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
		case <-time.After(time.Second):
		}
	}
}

// List возвращает все раздачи с состоянием.
//
// Особенность TorrServer (проверено на стенде, issue 1 прогона 2026-10-25): раздача,
// добавленная с save_to_db=true, но не поднятая в памяти мотора, приходит с
// stat=5 («Torrent in db») и нулями по скоростям/сидам/пирам. Нули врут: это не
// «раздача мертва», а «мотор её не загрузил». Поэтому такие элементы добираем
// запросом action=get — он поднимает раздачу в памяти, и list отдаёт настоящие
// скорости, сиды и пиры. Ошибка добора не портит список: элемент остаётся с
// InDB=true, и интерфейс честно пишет «в базе, не запущена».
func (c *Client) List(ctx context.Context) ([]Info, error) {
	return c.list(ctx, true)
}

// list — общая часть List/Stats. activate=false нужен там, где важна скорость,
// а не полнота: /health и агрегаты не должны ждать добора статусов из БД.
func (c *Client) list(ctx context.Context, activate bool) ([]Info, error) {
	var resp torrentsResponse
	if _, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "list"}, &resp); err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(resp.Torrents))
	var pending []int
	for _, t := range resp.Torrents {
		out = append(out, convertInfo(t))
		if t.Stat == statInDB {
			pending = append(pending, len(out)-1)
		}
	}
	if activate && len(pending) > 0 {
		c.activate(ctx, out, pending)
	}
	return out, nil
}

// activate поднимает в моторе раздачи, лежащие только в БД (stat=5), и подменяет
// их нулевые состояния настоящими.
//
// Ограничения выбраны так, чтобы «Загрузки» не ждали мотор:
//   - не больше listActivateWorkers запросов одновременно;
//   - общий бюджет listActivateTimeout на весь добор (панель опрашивает список
//     раз в несколько секунд, зависать на нём нельзя);
//   - ошибка отдельной раздачи не влияет на остальные.
func (c *Client) activate(ctx context.Context, list []Info, idx []int) {
	actCtx, cancel := context.WithTimeout(ctx, listActivateTimeout)
	defer cancel()

	sem := make(chan struct{}, listActivateWorkers)
	var wg sync.WaitGroup
	for _, i := range idx {
		if list[i].Hash == "" {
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

// Get возвращает раздачу по хэшу.
func (c *Client) Get(ctx context.Context, hash string) (Info, error) {
	var resp torrentsResponse
	if _, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "get", Hash: hash}, &resp); err != nil {
		return Info{}, err
	}
	for _, t := range resp.Torrents {
		if strings.EqualFold(t.Hash, hash) {
			return convertInfo(t), nil
		}
	}
	if len(resp.Torrents) == 1 {
		return convertInfo(resp.Torrents[0]), nil
	}
	return Info{}, ErrNotFound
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
	var probe struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
			BitRate  string `json:"bit_rate"`
		} `json:"format"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return FileInfo{ID: fileID}, nil // ffprobe не ответил — не критично, обогащение «лучшее усилие»
	}
	out := FileInfo{ID: fileID}
	for _, s := range probe.Streams {
		switch s.CodecType {
		case "video":
			if out.VCodec == "" {
				out.VCodec, out.Width, out.Height = s.CodecName, s.Width, s.Height
			}
		case "audio":
			if out.ACodec == "" {
				out.ACodec = s.CodecName
			}
		}
	}
	if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil {
		out.DurationSec = int(d)
	}
	if br, err := strconv.ParseInt(probe.Format.BitRate, 10, 64); err == nil {
		out.BitrateKbps = int(br / 1000)
	}
	return out, nil
}

// Remove удаляет раздачу (action=drop; dropCache — с очисткой файлов кэша).
func (c *Client) Remove(ctx context.Context, hash string, dropCache bool) error {
	if dropCache {
		// /gst/remove закрывает активные GStreamer-сессии, иначе файлы кэша могут быть заняты.
		_, _ = c.do(ctx, http.MethodGet, "/gst/remove", nil, nil)
	}
	_, err := c.do(ctx, http.MethodPost, "/torrents", torrentsRequest{Action: "drop", Hash: hash}, nil)
	return err
}

// Preload просит мотор «подкачать» первые секунды файла.
// TorrServer не имеет отдельного эндпоинта preload — используем probe/ffp: он заставляет
// мотор читать начало файла (что и даёт прогрев первых секунд) — docs/06 §7.
func (c *Client) Preload(ctx context.Context, hash string, fileID, seconds int) error {
	if seconds <= 0 {
		seconds = 60
	}
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/ffp/%s/%d", hash, fileID), nil, nil); err != nil {
		return err
	}
	return nil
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
	return fmt.Sprintf("%s/gst/%s/master.m3u8?id=%d", c.base, hash, fileID)
}

// PlaylistURLRaw — то же, но с явным путём (video.m3u8/seg/*) — используется в HLS-прокси.
func (c *Client) PlaylistURLRaw(hash, file string) string {
	if file == "" {
		file = "master.m3u8"
	}
	return fmt.Sprintf("%s/gst/%s/%s", c.base, hash, url.PathEscape(file))
}

// Heartbeat продлевает жизнь GStreamer-сессии (иначе TorrServer её закрывает).
func (c *Client) Heartbeat(ctx context.Context, hash string) error {
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/gst/%s/heartbeat", hash), nil, nil)
	return err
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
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
	info := Info{
		Hash: t.Hash, Title: t.Title, State: t.State, Progress: t.Progress,
		DownBPS: t.Speed.Down, UpBPS: max64(t.Speed.Up, t.UploadSpeed),
		Seeds: t.Seeders, Peers: max64Int(t.TotalPeers, t.Leechers),
		Bytes: t.LoadedSize,
		Stat:  t.Stat, InDB: t.Stat == statInDB,
	}
	for _, f := range t.FileStats {
		info.Files = append(info.Files, FileInfo{ID: f.ID, Path: f.Path, Size: f.Size})
	}
	if len(info.Files) == 0 {
		for _, f := range t.Files {
			info.Files = append(info.Files, FileInfo{ID: f.ID, Path: f.Path, Size: f.Size})
		}
	}
	return info
}

// hashFromMagnet достаёт btih из magnet-ссылки (hex или base32 → приводим к hex-виду как есть).
func hashFromMagnet(magnet string) string {
	u, err := url.Parse(magnet)
	if err != nil {
		return ""
	}
	xt := u.Query().Get("xt")
	const prefix = "urn:btih:"
	if !strings.HasPrefix(strings.ToLower(xt), prefix) {
		return ""
	}
	return strings.ToLower(xt[len(prefix):])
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
