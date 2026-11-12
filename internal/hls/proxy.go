// Package hls — HLS-прокси: генерация/переписывание плейлистов, раздача сегментов (docs/06 §6).
//
// ТВ всегда ходит ТОЛЬКО на наши адреса (:8001). Источник бывает двух видов:
//   - TorrServer `/gst/<hash>/...` (ремукс/транскод уже сделан мотором) — плейлист переписываем;
//   - ffmpeg на нашем ПК (локальный файл: ремукс/транскод) — сегменты пишем в кэш сессии.
package hls

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/log"
	"orc/internal/playback"
	"orc/internal/torrent"
)

// ErrSegmentNotReady — сегмент ещё не готов: API держит соединение 15 с и отдаёт 503 SOURCE_NOT_READY.
var ErrSegmentNotReady = errors.New("сегмент ещё не готов")

// ErrInvalidSession — идентификатор сессии не того формата, что создаёт Registry.New.
// Возвращается до любых операций с файловой системой: сессия приходит из URL,
// а Stop удаляет каталог через os.RemoveAll.
var ErrInvalidSession = errors.New("некорректный идентификатор сессии")

// ErrSessionRunning — ffmpeg этой сессии уже работает: второй процесс писал бы
// в тот же каталог кэша и первый оставался бы без владельца.
var ErrSessionRunning = errors.New("ffmpeg для сессии уже запущен")

// ErrTooManyStreams — исчерпан лимит ffmpeg.maxConcurrent.
var ErrTooManyStreams = errors.New("достигнут лимит одновременных потоков")

// ErrInvalidFileName — имя файла сессии не является безопасным относительным путём.
var ErrInvalidFileName = errors.New("некорректное имя файла сессии")

// ErrPlaylistTooLarge — плейлист .m3u8 превысил защитный потолок 2 МБ (C20).
var ErrPlaylistTooLarge = errors.New("плейлист превышает лимит 2 МБ")

const maxPlaylistBytes = 2 << 20

// Proxy — HLS-прокси сессий.
type Proxy struct {
	cfg      *config.Config
	engine   torrent.Engine
	reg      *playback.Registry
	lg       *log.Logger
	sup      *execx.Supervisor
	cacheDir string
	/* Токен для URL не храним: AVPlay не умеет заголовки, поэтому токен несётся в
	   самих URL (мастер-плейлист, варианты, сегменты). Раньше он запоминался при
	   создании прокси, и после смены токена в веб-морде (POST /auth/token/rotate)
	   ТВ получал 401 на сегменты — то есть чёрный экран — до перезапуска orc
	   (ревью 25.10.2026, раунд 9). Теперь он вычисляется на каждый запрос. */

	mu    sync.Mutex
	procs map[string]*execx.Process // session → процесс ffmpeg
	errs  map[string]error
	// starting — сессии, для которых уже идёт запуск ffmpeg. Нужен, чтобы проверка
	// «сессия уже работает»/лимит и регистрация процесса были атомарны.
	starting map[string]bool
	// localSessions — сессии, чьи сегменты генерирует локальный ffmpeg (файл или
	// HTTP-поток TorrServer /play/<hash>/<id>), в отличие от проксирования /gst/.
	localSessions map[string]bool
}

// New создаёт прокси. cacheDir — data/cache/hls.
func New(cfg *config.Config, engine torrent.Engine, reg *playback.Registry, sup *execx.Supervisor, lg *log.Logger, cacheDir string) *Proxy {
	return &Proxy{
		cfg: cfg, engine: engine, reg: reg, lg: lg, sup: sup,
		cacheDir: cacheDir, procs: map[string]*execx.Process{}, errs: map[string]error{},
		starting: map[string]bool{}, localSessions: map[string]bool{},
	}
}

// AuthQuery — «?token=<токен>» для URL, которые открывает AVPlay, либо пустая строка,
// когда авторизация выключена. Публичная, потому что тот же суффикс нужен API
// (StreamURL в ответе /play) и веб-морде (постеры).
func AuthQuery(cfg *config.Config) string {
	if cfg == nil || !cfg.AuthRequired() {
		return ""
	}
	token := cfg.Token()
	if token == "" {
		return ""
	}
	return "?token=" + url.QueryEscape(token)
}

// tokenQuery — актуальный «?token=…» (пусто, если авторизация выключена).
func (p *Proxy) tokenQuery() string {
	if p == nil {
		return ""
	}
	return AuthQuery(p.cfg)
}

// withAuth дописывает токен к относительной ссылке из плейлиста, сохраняя её query.
func (p *Proxy) withAuth(uri string) string {
	q := p.tokenQuery()
	if q == "" {
		return uri
	}
	if strings.Contains(uri, "?") {
		return uri + "&" + strings.TrimPrefix(q, "?")
	}
	return uri + q
}

// cfgSnapshot потокобезопасно возвращает снимок конфига для чтения в прокси.
func (p *Proxy) cfgSnapshot() *config.Config {
	if p == nil || p.cfg == nil {
		return &config.Config{}
	}
	return p.cfg.Snapshot()
}

// BaseURL собирает базовый адрес HLS для ТВ: http://<IP ПК>:8001/api/v1/hls/<session>/.
func (p *Proxy) BaseURL(host string, session string) string {
	cfg := p.cfgSnapshot()
	return fmt.Sprintf("http://%s:%d/api/v1/hls/%s/", host, cfg.HTTP.HLSPort, url.PathEscape(session))
}

// sessionDir — каталог кэша сессии. Отказывает всему, что не является одним
// безопасным элементом пути внутри cacheDir: формат проверяется дважды —
// ValidSessionID и повторной проверкой filepath.Rel (защита от будущих
// изменений формата идентификаторов).
func (p *Proxy) sessionDir(session string) (string, error) {
	if !playback.ValidSessionID(session) {
		return "", ErrInvalidSession
	}
	dir := filepath.Join(p.cacheDir, session)
	rel, err := filepath.Rel(p.cacheDir, dir)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", ErrInvalidSession
	}
	return dir, nil
}

// Start готовит сессию: для локального файла или HTTP-потока TorrServer (InputURL)
// запускает ffmpeg (ремукс или транскод); если ни Path, ни InputURL не заданы,
// оставляет fallback на проксирование TorrServer /gst/.
func (p *Proxy) Start(ctx context.Context, s *playback.Session, src LocalSource) error {
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if s.SourceType == "torrent" && p.engine != nil {
		// Торкаем раздачу в моторе (Get внутри Heartbeat): поднимает из БД и
		// продлевает жизнь.
		if err := p.engine.Heartbeat(ctx, s.Hash); err != nil {
			return torrent.ErrNotReady
		}
		if src.Path == "" && src.InputURL == "" {
			return nil
		}
	}
	if src.Path == "" && src.InputURL == "" {
		return errors.New("hls: не задан источник для конвертации")
	}
	cfg := p.cfgSnapshot()
	args := p.ffmpegArgs(s, src, dir)
	if p.lg != nil {
		p.lg.Info("запускаю ffmpeg для HLS", "session", s.ID, "mode", s.Mode, "sourceType", s.SourceType)
	}
	// Резервируем сессию ДО запуска: одна сессия — один ffmpeg, и не больше
	// ffmpeg.maxConcurrent одновременно. Раньше здесь была только перезапись
	// p.procs[s.ID], лимит не применялся, а процесс запускался с ключом "ffmpeg"
	// (второй параллельный поток получал «ffmpeg уже запущен»).
	p.mu.Lock()
	if old := p.procs[s.ID]; old != nil && old.Running() {
		p.mu.Unlock()
		return ErrSessionRunning
	}
	if max := cfg.FFmpeg.MaxConcurrent; max > 0 && p.runningLocked() >= max {
		p.mu.Unlock()
		return ErrTooManyStreams
	}
	if p.starting == nil {
		p.starting = map[string]bool{}
	}
	if p.localSessions == nil {
		p.localSessions = map[string]bool{}
	}
	p.starting[s.ID] = true
	p.localSessions[s.ID] = true
	p.mu.Unlock()

	proc, err := p.sup.Start(ctx, execx.Cmd{
		Name:    "ffmpeg-" + s.ID,
		Path:    cfg.Resolve(cfg.FFmpeg.Path),
		Args:    args,
		Dir:     cfg.BaseDir(),
		LogPath: filepath.Join(cfg.Resolve(cfg.Log.Dir), "ffmpeg-"+s.ID+".log"),
	})
	if err != nil {
		p.mu.Lock()
		delete(p.starting, s.ID)
		delete(p.localSessions, s.ID)
		p.mu.Unlock()
		return fmt.Errorf("не удалось запустить ffmpeg: %w", err)
	}
	p.mu.Lock()
	p.procs[s.ID] = proc
	delete(p.starting, s.ID)
	delete(p.errs, s.ID)
	p.mu.Unlock()
	go p.watchProc(s.ID, proc)
	// Ждём первых двух сегментов: до этого сессия не «прогрета» (docs/06 §6, п. 6).
	if err := p.waitSegments(ctx, s.ID, 2, time.Duration(cfg.Playback.PlayTimeoutSec)*time.Second); err != nil {
		// Неуспешный старт не должен оставлять работающий процесс и запись в картах.
		p.stopProc(s.ID, proc)
		return err
	}
	return nil
}

// watchProc снимает запись о процессе после его завершения и запоминает ошибку
// только своего процесса (перезапуск сессии не должен её затирать).
func (p *Proxy) watchProc(session string, proc *execx.Process) {
	<-proc.Done()
	err := proc.ExitErr()
	p.mu.Lock()
	if cur := p.procs[session]; cur == proc {
		delete(p.procs, session)
	}
	if err != nil {
		p.errs[session] = err
	} else {
		delete(p.errs, session)
	}
	p.mu.Unlock()
	if err != nil && p.lg != nil {
		p.lg.Error("ffmpeg завершился с ошибкой", "session", session, "err", err.Error())
	}
}

// stopProc останавливает конкретный процесс сессии и убирает записи о нём.
func (p *Proxy) stopProc(session string, proc *execx.Process) {
	p.mu.Lock()
	if cur := p.procs[session]; cur == proc {
		delete(p.procs, session)
	}
	delete(p.starting, session)
	delete(p.localSessions, session)
	p.mu.Unlock()
	if proc != nil && proc.Running() {
		_ = proc.Stop(3 * time.Second)
	}
}

// runningLocked считает живые процессы ffmpeg; вызывать под p.mu.
func (p *Proxy) runningLocked() int {
	n := 0
	for _, proc := range p.procs {
		if proc.Running() {
			n++
		}
	}
	return n
}

// Stop завершает сессию: останавливает ffmpeg, чистит кэш сессии.
func (p *Proxy) Stop(session string) {
	dir, err := p.sessionDir(session)
	if err != nil {
		if p.lg != nil {
			p.lg.Warn("отклонена остановка сессии с некорректным id", "session", session, "err", err.Error())
		}
		return
	}
	p.mu.Lock()
	proc := p.procs[session]
	delete(p.procs, session)
	delete(p.errs, session)
	delete(p.starting, session)
	delete(p.localSessions, session)
	p.mu.Unlock()
	if proc != nil {
		_ = proc.Stop(3 * time.Second)
	}
	if err := os.RemoveAll(dir); err != nil && p.lg != nil {
		p.lg.Warn("не удалось удалить кэш сессии", "session", session, "err", err.Error())
	}
}

// StopAll используется при выключении orc.
func (p *Proxy) StopAll() {
	p.mu.Lock()
	sessions := make([]string, 0, len(p.procs))
	for id := range p.procs {
		sessions = append(sessions, id)
	}
	p.mu.Unlock()
	for _, id := range sessions {
		p.Stop(id)
	}
}

func (p *Proxy) usesTorrServerGST(s *playback.Session) bool {
	if s == nil || s.SourceType != "torrent" || p.engine == nil {
		return false
	}
	p.mu.Lock()
	local := p.localSessions != nil && p.localSessions[s.ID]
	p.mu.Unlock()
	return !local
}

// MasterPlaylist отдаёт мастер-плейлист сессии, переписанный на наши адреса.
func (p *Proxy) MasterPlaylist(ctx context.Context, s *playback.Session) ([]byte, error) {
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return nil, err
	}
	if p.usesTorrServerGST(s) {
		name, err := torrentMasterPlaylistName(s.FileID)
		if err != nil {
			return nil, err
		}
		raw, err := p.fetchTorrServer(ctx, s.Hash, name)
		if err != nil {
			return nil, err
		}
		if len(raw) > maxPlaylistBytes {
			return nil, ErrPlaylistTooLarge
		}
		return p.rewritePlaylist(ctx, raw, s, ""), nil
	}
	// Локальный кэш сессии: сюда пишет ffmpeg и для файла, и для торрента (InputURL).
	cfg := p.cfgSnapshot()
	b, err := p.waitPlaylistFile(ctx, dir, "master.m3u8", time.Duration(cfg.Playback.PlayTimeoutSec)*time.Second)
	if err != nil {
		return nil, err
	}
	return p.rewritePlaylist(ctx, b, s, ""), nil
}

// torrentMasterPlaylistName формирует путь GST-плейлиста для выбранного
// TorrServer file ID. TorrServer требует index (либо id/fileID) в query;
// без него /gst/:hash/master.m3u8 отвечает 400 BAD_SOURCE.
func torrentMasterPlaylistName(fileID int) (string, error) {
	if fileID <= 0 {
		return "", errors.New("hls: не указан файл раздачи для GST-плейлиста")
	}
	return "master.m3u8?index=" + strconv.Itoa(fileID), nil
}

// File отдаёт файл сессии: сегмент, init-файл или вариант плейлиста.
// Совместимая обёртка без query (тесты и внутренние вызовы).
func (p *Proxy) File(ctx context.Context, s *playback.Session, name string) ([]byte, string, error) {
	return p.FileRequest(ctx, s, name, "")
}

// FileRequest отдаёт файл сессии с сохранением query upstream (TorrServer отдаёт
// варианты как `video.m3u8?audio=2`). Имя может быть вложенным: `seg/1.m4s`,
// `init.mp4`, `subs/ru.m3u8` — раньше маршрут принимал только один сегмент пути,
// а File запрещал `/`, поэтому такие сегменты отдавали 404 (ревью 2026-10-29, C07).
func (p *Proxy) FileRequest(ctx context.Context, s *playback.Session, name, rawQuery string) ([]byte, string, error) {
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return nil, "", err
	}
	clean, err := NormalizeFileName(name)
	if err != nil {
		return nil, "", err
	}
	// Вариант-плейлист (video.m3u8 / subs/*.m3u8) — переписываем на наши URL и режем потолком 2 МБ.
	if strings.HasSuffix(clean, ".m3u8") {
		var raw []byte
		if p.usesTorrServerGST(s) {
			raw, err = p.fetchTorrServer(ctx, s.Hash, p.withUpstreamQuery(clean, s.FileID, rawQuery))
			if err != nil {
				return nil, "", err
			}
			if len(raw) > maxPlaylistBytes {
				return nil, "", ErrPlaylistTooLarge
			}
		} else {
			raw, err = p.waitPlaylistFile(ctx, dir, clean, 15*time.Second)
			if err != nil {
				return nil, "", err
			}
		}
		return p.rewritePlaylist(ctx, raw, s, clean), "application/vnd.apple.mpegurl", nil
	}

	if p.usesTorrServerGST(s) {
		raw, err := p.fetchTorrServer(ctx, s.Hash, p.withUpstreamQuery(clean, 0, rawQuery))
		if err != nil {
			if errors.Is(err, torrent.ErrNotFound) {
				return nil, "", ErrSegmentNotReady
			}
			return nil, "", err
		}
		return raw, contentTypeFor(clean), nil
	}
	f, _, err := p.waitOpenLocalSegment(ctx, dir, clean, 15*time.Second)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, "", err
	}
	return raw, contentTypeFor(clean), nil
}

// ServeFile потоково отдаёт сегмент или плейлист сессии в HTTP-ответ без чтения
// медиа-сегментов (.ts, .m4s, .mp4) целиком в память (C20) и с защитой от симлинков (C03).
func (p *Proxy) ServeFile(ctx context.Context, w http.ResponseWriter, r *http.Request, s *playback.Session, name, rawQuery string) error {
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return err
	}
	clean, err := NormalizeFileName(name)
	if err != nil {
		return err
	}
	if strings.HasSuffix(clean, ".m3u8") || p.usesTorrServerGST(s) {
		body, ct, err := p.FileRequest(ctx, s, clean, rawQuery)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return nil
	}
	f, fi, err := p.waitOpenLocalSegment(ctx, dir, clean, 15*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", contentTypeFor(clean))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, path.Base(clean), fi.ModTime(), f)
	return nil
}

// NormalizeFileName проверяет, что имя файла сессии — безопасный относительный
// POSIX-путь без `..`, абсолютных корней и обратных слэшей.
func NormalizeFileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 512 {
		return "", ErrInvalidFileName
	}
	if strings.ContainsAny(name, "\\\x00") {
		return "", ErrInvalidFileName
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", ErrInvalidFileName
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrInvalidFileName
		}
	}
	return clean, nil
}

// withUpstreamQuery собирает путь для TorrServer: сохраняет query upstream, но
// вырезает наш токен (TorrServer о нём не знает, а в логах он не нужен) и
// добавляет index файла раздачи, если это плейлист, а index ещё не задан.
func (p *Proxy) withUpstreamQuery(name string, fileID int, rawQuery string) string {
	q, _ := url.ParseQuery(rawQuery)
	q.Del("token")
	if fileID > 0 && strings.HasSuffix(name, ".m3u8") &&
		q.Get("index") == "" && q.Get("id") == "" && q.Get("fileID") == "" {
		q.Set("index", strconv.Itoa(fileID))
	}
	if enc := q.Encode(); enc != "" {
		return name + "?" + enc
	}
	return name
}

// rewritePlaylist переписывает ссылки плейлиста на наши URL.
//
// Правила (ревью 2026-10-29, C07):
//   - относительная ссылка → путь внутри сессии с учётом каталога плейлиста
//     (`subs/ru.m3u8` + `chunk.m4s` → `subs/chunk.m4s`);
//   - абсолютный адрес TorrServer (`…/gst/<hash>/seg/1.m4s`) → локальный путь;
//   - любой другой абсолютный адрес остаётся как есть и НЕ получает наш токен:
//     раньше `#EXT-X-KEY:URI="https://чужой/ключ"` уезжал наружу с `?token=…`.
func (p *Proxy) rewritePlaylist(_ context.Context, raw []byte, s *playback.Session, base string) []byte {
	baseDir := path.Dir(base)
	if baseDir == "." || baseDir == "/" {
		baseDir = ""
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	rewritten := 0
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out.WriteString(line)
			out.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			// У части тегов внутри есть URI: #EXT-X-MAP:URI="init.mp4" (fMP4),
			// #EXT-X-KEY:URI="key.bin", #EXT-X-MEDIA:URI="audio.m3u8". Без токена
			// AVPlay получит на них 401 — то есть чёрный экран на fMP4/шифрованных
			// потоках, хотя TS-сегменты уже с токеном.
			if strings.Contains(trimmed, "URI=") {
				out.WriteString(p.rewriteAttrURIs(line, s, baseDir))
			} else {
				out.WriteString(line)
			}
			out.WriteByte('\n')
			continue
		}
		uri, local, ok := p.playlistURI(trimmed, s, baseDir)
		if !ok {
			// Строку не трогаем: подставлять свой токен в чужой адрес нельзя.
			out.WriteString(trimmed)
			out.WriteByte('\n')
			rewritten++
			continue
		}
		if local {
			uri = p.withAuth(uri)
		}
		out.WriteString(uri)
		out.WriteByte('\n')
		rewritten++
	}
	if err := sc.Err(); err != nil && p.lg != nil {
		p.lg.Warn("не удалось разобрать плейлист", "session", s.ID, "err", err.Error())
	}
	if rewritten > 0 {
		// Media Sequence растёт — просим плеер не кэшировать плейлист.
		out.WriteString("# ORC-REWRITTEN\n")
	}
	return out.Bytes()
}

// playlistURI приводит строку-URI к нашему относительному пути.
// local=false и ok=true — внешний адрес, отдаём как есть без токена.
func (p *Proxy) playlistURI(uri string, s *playback.Session, baseDir string) (out string, local, ok bool) {
	if rest, found := gstTail(uri, s.Hash); found {
		// Абсолютный адрес TorrServer уже содержит полный путь — каталог
		// плейлиста к нему не применяется.
		return rest, true, true
	}
	if isAbsoluteURI(uri) {
		if p.lg != nil {
			p.lg.Warn("плейлист ссылается на внешний адрес — токен не добавляю", "session", s.ID, "uri", log.RedactText(uri))
		}
		return uri, false, true
	}
	if strings.HasPrefix(uri, "/") {
		// Абсолютный путь на нашем хосте не относится к сессии — не подставляем.
		return uri, false, true
	}
	return joinURI(baseDir, uri), true, true
}

// gstTail вырезает хвост после /gst/<hash>/ из абсолютного или корневого адреса
// TorrServer. Возвращает found=false, если это не адрес этого hash.
func gstTail(uri, hash string) (string, bool) {
	marker := "/gst/"
	i := strings.Index(uri, marker)
	if i < 0 {
		return "", false
	}
	rest := uri[i+len(marker):]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", false
	}
	if hash != "" && rest[:slash] != hash {
		return "", false
	}
	return rest[slash+1:], true
}

// isAbsoluteURI — внешний адрес: либо схема (`scheme:`), либо префикс `//`.
//
// Схема по RFC 3986 регистронезависима, а URI приходит из торрент-контента, то есть
// из недоверенных данных. Сравнение по списку префиксов пропускало "HTTPS://host/key",
// "ftp://host/key" и адрес с ведущим пробелом — такой URI считался локальным, и
// rewriteAttrURIs дописывал к нему ?token=, уводя токен orc на чужой хост.
func isAbsoluteURI(uri string) bool {
	uri = strings.TrimLeft(uri, " \t")
	if strings.HasPrefix(uri, "//") {
		return true
	}
	colon := strings.IndexByte(uri, ':')
	if colon <= 0 {
		return false
	}
	for i := 0; i < colon; i++ {
		c := uri[i]
		alpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		digit := c >= '0' && c <= '9'
		if i == 0 && !alpha {
			return false
		}
		if !alpha && !digit && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// joinURI склеивает относительную ссылку с каталогом плейлиста, сохраняя query.
func joinURI(baseDir, uri string) string {
	pathPart, query := uri, ""
	if i := strings.IndexByte(uri, '?'); i >= 0 {
		pathPart, query = uri[:i], uri[i:]
	}
	if baseDir == "" {
		return pathPart + query
	}
	joined := path.Join(baseDir, pathPart)
	if strings.HasPrefix(joined, "../") || joined == ".." {
		// Ссылка выводит из сессии: отдадим как есть — наш обработчик ответит 400.
		return pathPart + query
	}
	return joined + query
}

// rewriteAttrURIs переписывает URI="…" внутри строки-тега, не трогая остальной
// текст. Внешние адреса остаются без токена.
func (p *Proxy) rewriteAttrURIs(line string, s *playback.Session, baseDir string) string {
	const marker = `URI="`
	var b strings.Builder
	rest := line
	for {
		i := strings.Index(rest, marker)
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(rest[:i+len(marker)])
		rest = rest[i+len(marker):]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			b.WriteString(rest)
			return b.String()
		}
		raw := rest[:j]
		if uri, local, ok := p.playlistURI(raw, s, baseDir); ok {
			if local && p.tokenQuery() != "" {
				b.WriteString(p.withAuth(uri))
			} else {
				b.WriteString(uri)
			}
		} else {
			b.WriteString(raw)
		}
		b.WriteByte('"')
		rest = rest[j+1:]
	}
}

// withAuthAttrs оставлен для совместимости: переписывает URI-атрибуты плейлиста.
func (p *Proxy) withAuthAttrs(line string) string {
	if p.tokenQuery() == "" {
		return line
	}
	const marker = `URI="`
	var b strings.Builder
	rest := line
	for {
		i := strings.Index(rest, marker)
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(rest[:i+len(marker)])
		rest = rest[i+len(marker):]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			b.WriteString(rest)
			return b.String()
		}
		raw := rest[:j]
		// Внешние и корневые адреса токен не получают: он ушёл бы чужому хосту.
		if isAbsoluteURI(raw) || strings.HasPrefix(raw, "/") {
			b.WriteString(raw)
		} else {
			b.WriteString(p.withAuth(raw))
		}
		b.WriteByte('"')
		rest = rest[j+1:]
	}
}

// fetchTorrServer тянет файл из TorrServer (только локально).
func (p *Proxy) fetchTorrServer(ctx context.Context, hash, name string) ([]byte, error) {
	type rawFetcher interface {
		FetchRaw(ctx context.Context, path string) ([]byte, error)
	}
	if rf, ok := p.engine.(rawFetcher); ok {
		return rf.FetchRaw(ctx, fmt.Sprintf("/gst/%s/%s", hash, name))
	}
	return nil, errors.New("движок не поддерживает прямой fetch (нужен FetchRaw)")
}

// ensureSafeLocalPath проверяет, что относительный путь clean внутри каталога сессии dir
// не содержит симлинков (os.Lstat по всем компонентам) и после EvalSymlinks остаётся строго внутри dir (C03).
func ensureSafeLocalPath(dir, clean string) (string, error) {
	local := filepath.Join(dir, filepath.FromSlash(clean))
	if rel, relErr := filepath.Rel(dir, local); relErr != nil || rel == "." || rel == ".." ||
		filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", ErrInvalidFileName
	}
	cur := dir
	for _, seg := range strings.Split(clean, "/") {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", ErrInvalidFileName
		}
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	realLocal, err := filepath.EvalSymlinks(local)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realDir, realLocal)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", ErrInvalidFileName
	}
	return realLocal, nil
}

func (p *Proxy) waitPlaylistFile(ctx context.Context, dir, clean string, timeout time.Duration) ([]byte, error) {
	sessionID := filepath.Base(dir)
	deadline := time.Now().Add(timeout)
	for {
		if err := p.errForSession(sessionID); err != nil {
			return nil, fmt.Errorf("поток недоступен: %w", err)
		}
		resolved, err := ensureSafeLocalPath(dir, clean)
		if errors.Is(err, ErrInvalidFileName) {
			return nil, ErrInvalidFileName
		}
		if err == nil {
			f, oerr := os.Open(resolved)
			if oerr == nil {
				b, rerr := io.ReadAll(io.LimitReader(f, maxPlaylistBytes+1))
				_ = f.Close()
				if rerr == nil && len(b) > maxPlaylistBytes {
					return nil, ErrPlaylistTooLarge
				}
				if rerr == nil && len(b) > 0 {
					return b, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, ErrSegmentNotReady
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (p *Proxy) waitOpenLocalSegment(ctx context.Context, dir, clean string, timeout time.Duration) (*os.File, os.FileInfo, error) {
	sessionID := filepath.Base(dir)
	deadline := time.Now().Add(timeout)
	for {
		if err := p.errForSession(sessionID); err != nil {
			return nil, nil, fmt.Errorf("поток недоступен: %w", err)
		}
		resolved, err := ensureSafeLocalPath(dir, clean)
		if errors.Is(err, ErrInvalidFileName) {
			return nil, nil, ErrInvalidFileName
		}
		if err == nil {
			f, oerr := os.Open(resolved)
			if oerr == nil {
				fi, serr := f.Stat()
				if serr == nil && !fi.IsDir() && fi.Size() > 0 {
					return f, fi, nil
				}
				_ = f.Close()
			}
		}
		if time.Now().After(deadline) {
			return nil, nil, ErrSegmentNotReady
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (p *Proxy) waitSegments(ctx context.Context, session string, want int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	dir := filepath.Join(p.cacheDir, session)
	for {
		if err := p.errForSession(session); err != nil {
			return fmt.Errorf("ffmpeg: %w", err)
		}
		n := countSegments(dir)
		if n >= want {
			return nil
		}
		// Короткий файл (клип на несколько секунд) даёт один сегмент и
		// завершённый плейлист: ffmpeg уже закончил, второго сегмента не будет
		// никогда, и ожидание «2 сегментов» давало вечный 424 на клипе
		// (ревью 2026-10-29, C15). ENDLIST отличает готовый поток от
		// незавершённого старта.
		if n > 0 && playlistComplete(filepath.Join(dir, "master.m3u8")) {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrSegmentNotReady
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (p *Proxy) errForSession(session string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.errs[session]
}

// playlistComplete сообщает, что плейлист дописан до ENDLIST: ffmpeg закончил
// сегментирование (нужно коротким файлам, где сегментов меньше ожидаемых).
func playlistComplete(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || fi.Size() == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxPlaylistBytes))
	if err != nil || len(b) == 0 {
		return false
	}
	return bytes.Contains(b, []byte("#EXT-X-ENDLIST"))
}

func countSegments(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".m4s") {
			n++
		}
	}
	return n
}

// CleanupCache чистит кэш сессий старше cacheCleanupDays (вызывается задачей по расписанию).
func (p *Proxy) CleanupCache(olderThan time.Duration) (int, error) {
	entries, err := os.ReadDir(p.cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	cut := time.Now().Add(-olderThan)
	removed := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cut) {
			if err := os.RemoveAll(filepath.Join(p.cacheDir, e.Name())); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// ---------- ffmpeg ----------

// LocalSource — что конвертируем (локальный файл или HTTP-поток TorrServer).
// InputHeaders никогда не пишутся в лог: там может быть Authorization: Basic для TorrServer.
type LocalSource struct {
	Path         string
	InputURL     string
	InputHeaders []string
	AudioIdx     int
	DurationSec  float64
	StartSec     float64
}

func formatFFmpegHeaders(headers []string) string {
	if len(headers) == 0 {
		return ""
	}
	var b strings.Builder
	for _, h := range headers {
		trimmed := strings.TrimRight(strings.TrimSpace(h), "\r\n")
		if trimmed == "" {
			continue
		}
		b.WriteString(trimmed)
		b.WriteString("\r\n")
	}
	return b.String()
}

// ffmpegArgs собирает командную строку ffmpeg для HLS (docs/06 §6).
// Важно: `-force_key_frames` имеет смысл ТОЛЬКО при перекодировании — при `-c copy`
// флаги игнорируются, и границы сегментов берутся по существующим keyframe.
func (p *Proxy) ffmpegArgs(s *playback.Session, src LocalSource, dir string) []string {
	cfg := p.cfgSnapshot()
	seg := cfg.Playback.SegmentSec
	args := []string{"-hide_banner", "-loglevel", "warning", "-y"}
	input := src.Path
	if src.InputURL != "" {
		input = src.InputURL
		args = append(args, "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5")
		if hdrs := formatFFmpegHeaders(src.InputHeaders); hdrs != "" {
			args = append(args, "-headers", hdrs)
		}
	}
	if src.StartSec > 0 {
		args = append(args, "-ss", strconv.FormatFloat(src.StartSec, 'f', 3, 64))
	}
	// -re: читаем вход со скоростью воспроизведения. Без него ffmpeg кодирует
	// быстрее реального времени, окно из hlsCacheSegments проскакивает раньше,
	// чем ТВ успевает скачать сегменты, и delete_segments удаляет ещё нужное.
	args = append(args, "-re", "-i", input)

	switch s.Mode {
	case playback.ModeRemux:
		// Видео копируем, звук переводим в AAC (совместимость с UE49MU6100).
		args = append(args, "-map", "0:v:0", "-c:v", "copy")
		args = append(args, "-map", fmt.Sprintf("0:a:%d?", src.AudioIdx), "-c:a", "aac", "-ac", "2", "-b:a", "192k")
	case playback.ModeTranscode:
		// Управление качеством зависит от энкодера: -crf понимают только
		// libx264/libx265. NVENC/QSV на -crf падают («crf not supported»), то
		// есть при h264Encoder=h264_nvenc транскод не запускался вовсе
		// (найдено при разборе C14, ревью 2026-10-29).
		args = append(args, "-map", "0:v:0", "-c:v", p.videoCodec())
		args = append(args, p.qualityArgs()...)
		/* Бюджет канала: CRF не ограничивает пики, и «перекодированный» файл
		   100 Мбит/с всё равно не влезал в 63 Мбит/с ТВ (ревью 2026-10-29, C14).
		   -maxrate режет пиковую скорость, -bufsize (2×) — окно VBV. */
		if s.MaxBitrateKbps > 0 {
			args = append(args,
				"-maxrate", strconv.Itoa(s.MaxBitrateKbps)+"k",
				"-bufsize", strconv.Itoa(2*s.MaxBitrateKbps)+"k")
		}
		if vf := transcodeFilters(s); vf != "" {
			args = append(args, "-vf", vf)
		}
		args = append(args,
			"-pix_fmt", "yuv420p",
			// keyframe-выравнивание: только здесь флаг имеет эффект (перекодирование включено).
			"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", seg),
			"-sc_threshold", "0",
			"-map", fmt.Sprintf("0:a:%d?", src.AudioIdx), "-c:a", "aac", "-ac", "2", "-b:a", "192k")
	}
	// Храним только последние hlsCacheSegments сегментов (docs/06 §6, п. 3):
	// раньше параметр не использовался, жил EVENT-плейлист, и кэш рос без границы.
	// Сегменты старше окна удаляет сам ffmpeg; плейлист скользящий (MEDIA-SEQUENCE
	// растёт), поэтому ссылок на удалённые файлы в нём нет.
	cacheSegments := cfg.Playback.HLSCacheSegments
	if cacheSegments <= 0 {
		cacheSegments = 12
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(seg),
		"-hls_list_size", strconv.Itoa(cacheSegments),
		"-hls_flags", "delete_segments+independent_segments",
		"-hls_segment_type", "mpegts", // TS-сегменты: у Tizen 3.0 fMP4-HLS проблемный (T-5)
		"-hls_segment_filename", filepath.Join(dir, "seg-%06d.ts"),
		filepath.Join(dir, "master.m3u8"))
	return args
}

// transcodeFilters собирает -vf для транскода: тонемап HDR10→SDR и ограничение
// разрешения. Порядок важен: сначала тонемап в исходном разрешении, затем
// уменьшение — так zscale не работает с уже прореженной хромой.
//
// Тонемап требует ffmpeg, собранный с zimg (фильтр zscale). Без него ffmpeg
// завершится с ошибкой «No such filter: 'zscale'», и это честнее, чем отдать
// на SDR-панель HDR-поток с блёклыми цветами (docs/06 §6, п. 4).
func transcodeFilters(s *playback.Session) string {
	parts := make([]string, 0, 2)
	if s != nil && s.HDRToSDR {
		parts = append(parts, "zscale=t=linear:npl=100,format=gbrpf32le,"+
			"zscale=p=bt709,tonemap=tonemap=hable:desat=0,"+
			"zscale=t=bt709:m=bt709:r=tv,format=yuv420p")
	}
	if s != nil && s.MaxHeight > 0 {
		// Одинарные кавычки оставляем в самой строке: запятая внутри min() —
		// аргумент выражения, а не разделитель фильтров.
		parts = append(parts, fmt.Sprintf("scale=-2:'min(ih,%d)'", s.MaxHeight))
	}
	return strings.Join(parts, ",")
}

// qualityArgs — параметры кодирования под конкретный энкодер.
//
// libx264: CRF 20 — «визуально прозрачно» при разумном CPU.
// NVENC: VBR + CQ 20 и -b:v 0 (иначе CQ игнорируется и включается CBR).
// QSV: global_quality (аналог CQ) + veryfast (у QSV нет x264-пресетов).
func (p *Proxy) qualityArgs() []string {
	switch p.videoCodec() {
	case "h264_nvenc":
		return []string{"-preset", "p4", "-rc", "vbr", "-cq", "20", "-b:v", "0"}
	case "h264_qsv":
		return []string{"-preset", "veryfast", "-global_quality", "20"}
	default:
		return []string{"-preset", "veryfast", "-crf", "20"}
	}
}

func (p *Proxy) videoCodec() string {
	cfg := p.cfgSnapshot()
	switch strings.ToLower(cfg.FFmpeg.H264Encoder) {
	case "libx264", "h264_qsv", "h264_nvenc":
		return cfg.FFmpeg.H264Encoder
	default:
		// auto: аппаратный энкодер выбирается только когда он реально есть (Sprint 2, T-3).
		return "libx264"
	}
}

// KeyframeTimes вытаскивает времена keyframe'ов файла — нужно для точной нарезки ремукса.
// Реализовано вызовом ffprobe: `-show_frames -select_streams v -skip_frame nokey`.
func KeyframeTimes(ctx context.Context, sup *execx.Supervisor, ffprobe string, path string) ([]float64, error) {
	out, err := sup.Run(ctx, 60*time.Second, ffprobe,
		"-v", "error", "-select_streams", "v:0", "-skip_frame", "nokey",
		"-show_entries", "frame=pts_time", "-of", "csv=p=0", path)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)`)
	var times []float64
	for _, line := range strings.Split(string(out), "\n") {
		m := re.FindStringSubmatch(line)
		if len(m) < 2 {
			continue
		}
		if t, err := strconv.ParseFloat(m[1], 64); err == nil {
			times = append(times, t)
		}
	}
	return times, nil
}

func contentTypeFor(name string) string {
	switch {
	case strings.HasSuffix(name, ".ts"):
		return "video/mp2t"
	case strings.HasSuffix(name, ".m4s"), strings.HasSuffix(name, ".mp4"):
		return "video/mp4"
	case strings.HasSuffix(name, ".vtt"):
		return "text/vtt; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}
