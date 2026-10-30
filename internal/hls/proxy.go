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
	slots chan struct{} // ограничение одновременных локальных ffmpeg
}

// New создаёт прокси. cacheDir — data/cache/hls.
func New(cfg *config.Config, engine torrent.Engine, reg *playback.Registry, sup *execx.Supervisor, lg *log.Logger, cacheDir string) *Proxy {
	maxConcurrent := 1
	if cfg != nil && cfg.FFmpeg.MaxConcurrent > 0 {
		maxConcurrent = cfg.FFmpeg.MaxConcurrent
	}
	return &Proxy{
		cfg: cfg, engine: engine, reg: reg, lg: lg, sup: sup,
		cacheDir: cacheDir, procs: map[string]*execx.Process{}, errs: map[string]error{},
		slots: make(chan struct{}, maxConcurrent),
	}
}

// AuthQuery — «?token=<токен>» для URL, которые открывает AVPlay, либо пустая строка,
// когда авторизация выключена. Публичная, потому что тот же суффикс нужен API
// (StreamURL в ответе /play) и веб-морде (постеры).
func AuthQuery(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	auth := cfg.AuthSnapshot()
	if auth.Disabled || auth.Token == "" {
		return ""
	}
	return "?token=" + url.QueryEscape(auth.Token)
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

// BaseURL собирает базовый адрес HLS для ТВ: http://<IP ПК>:8001/api/v1/hls/<session>/.
func (p *Proxy) BaseURL(host string, session string) string {
	return fmt.Sprintf("http://%s:%d/api/v1/hls/%s/", host, p.cfg.HTTP.HLSPort, session)
}

// Start готовит сессию: для torrent+remux/transcode достаточно TorrServer,
// для локального файла запускаем ffmpeg (ремукс или транскод).
func (p *Proxy) Start(ctx context.Context, s *playback.Session, src LocalSource) error {
	if ctx == nil {
		ctx = context.Background()
	}
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if s.SourceType == "torrent" && p.engine != nil {
		// Торкаем раздачу в моторе (Get внутри Heartbeat): поднимает из БД и
		// продлевает жизнь. Доступность самого /gst плейлиста здесь НЕ
		// проверяем: раньше гейтом был /gst heartbeat, и на штатном моторе
		// без GST-сессии старт падал ещё до плейлиста. Ошибку GST честно
		// покажет запрос master.m3u8; direct-торренты сюда не попадают.
		if err := p.engine.Heartbeat(ctx, s.Hash); err != nil {
			return torrent.ErrNotReady
		}
		return nil
	}
	if src.Path == "" {
		return errors.New("hls: не задан файл для конвертации")
	}
	args := p.ffmpegArgs(s, src, dir)
	if p.slots != nil {
		timeout := time.Duration(p.cfg.Snapshot().Playback.PlayTimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 20 * time.Second
		}
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		select {
		case p.slots <- struct{}{}:
			cancel()
		case <-waitCtx.Done():
			cancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			return ErrSegmentNotReady
		}
	}
	releaseSlot := func() {
		if p.slots != nil {
			<-p.slots
		}
	}
	if p.lg != nil {
		p.lg.Info("запускаю ffmpeg для HLS", "session", s.ID, "mode", s.Mode)
	}
	proc, err := p.sup.Start(ctx, execx.Cmd{
		Name:    "ffmpeg",
		Key:     "ffmpeg:" + s.ID,
		Path:    p.cfg.Resolve(p.cfg.FFmpeg.Path),
		Args:    args,
		Dir:     p.cfg.BaseDir(),
		LogPath: filepath.Join(p.cfg.Resolve(p.cfg.Log.Dir), "ffmpeg-"+s.ID+".log"),
	})
	if err != nil {
		releaseSlot()
		return fmt.Errorf("не удалось запустить ffmpeg: %w", err)
	}
	p.mu.Lock()
	p.procs[s.ID] = proc
	p.mu.Unlock()
	go func() {
		<-proc.Done()
		exitErr := proc.ExitErr()
		p.mu.Lock()
		owned := p.procs[s.ID] == proc
		if owned {
			delete(p.procs, s.ID)
			if exitErr != nil {
				p.errs[s.ID] = exitErr
			}
		}
		p.mu.Unlock()
		releaseSlot()
		if owned && exitErr != nil && p.lg != nil {
			p.lg.Error("ffmpeg завершился с ошибкой", "session", s.ID, "err", exitErr.Error())
		}
	}()
	// Ждём первых двух сегментов: до этого сессия не «прогрета» (docs/06 §6.5).
	if err := p.waitSegments(ctx, s.ID, 2, time.Duration(p.cfg.Snapshot().Playback.PlayTimeoutSec)*time.Second); err != nil {
		p.Stop(s.ID)
		return err
	}
	return nil
}

// Stop завершает сессию: останавливает ffmpeg, чистит кэш сессии.
func (p *Proxy) Stop(session string) {
	if p == nil {
		return
	}
	dir, err := p.sessionDir(session)
	if err != nil {
		if p.lg != nil {
			p.lg.Warn("отказано в очистке кэша: некорректный id сессии", "session", session)
		}
		return
	}
	p.mu.Lock()
	proc := p.procs[session]
	delete(p.procs, session)
	delete(p.errs, session)
	p.mu.Unlock()
	if proc != nil {
		_ = proc.Stop(3 * time.Second)
	}
	if err := os.RemoveAll(dir); err != nil && p.lg != nil {
		p.lg.Warn("не удалось удалить кэш сессии", "session", session, "err", err.Error())
	}
}

// sessionDir принимает только один непустой компонент пути. Проверка нужна и
// здесь, на файловой операции, и в Start: HTTP PathValue уже может содержать
// результат декодирования percent-escape (например, ".." из %2e%2e).
func (p *Proxy) sessionDir(session string) (string, error) {
	if p == nil || p.cacheDir == "" || session == "" || session == "." || session == ".." ||
		strings.ContainsAny(session, `/\\:`) || strings.ContainsRune(session, '\x00') || filepath.IsAbs(session) {
		return "", errors.New("hls: некорректный id сессии")
	}
	dir := filepath.Join(p.cacheDir, session)
	rel, err := filepath.Rel(p.cacheDir, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("hls: id сессии выходит за пределы кэша")
	}
	return dir, nil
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

// MasterPlaylist отдаёт мастер-плейлист сессии, переписанный на наши адреса.
func (p *Proxy) MasterPlaylist(ctx context.Context, s *playback.Session) ([]byte, error) {
	if s.SourceType == "torrent" && p.engine != nil {
		name, err := torrentMasterPlaylistName(s.FileID)
		if err != nil {
			return nil, err
		}
		raw, err := p.fetchTorrServer(ctx, s.Hash, name)
		if err != nil {
			return nil, err
		}
		return p.rewritePlaylist(ctx, raw, s, ""), nil
	}
	// Локальный файл: ffmpeg пишет master.m3u8 прямо в кэш сессии.
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "master.m3u8")
	b, err := p.waitFile(ctx, path, time.Duration(p.cfg.Snapshot().Playback.PlayTimeoutSec)*time.Second)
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
func (p *Proxy) File(ctx context.Context, s *playback.Session, name string) ([]byte, string, error) {
	fileName, upstreamQuery, _ := strings.Cut(name, "?")
	if fileName == "" || strings.Contains(fileName, "\\") || strings.Contains(fileName, ":") || strings.ContainsRune(fileName, '\x00') ||
		strings.HasPrefix(fileName, "/") || path.Clean(fileName) != fileName ||
		fileName == "." || fileName == ".." || strings.HasPrefix(fileName, "../") {
		return nil, "", errors.New("некорректный путь файла")
	}
	upstreamName := fileName
	if upstreamQuery != "" {
		upstreamName += "?" + upstreamQuery
	}
	// Вариант-плейлист (video.m3u8 / subs/*.m3u8) от TorrServer — переписываем на наши URL.
	if strings.HasSuffix(fileName, ".m3u8") {
		var raw []byte
		var err error
		if s.SourceType == "torrent" && p.engine != nil {
			raw, err = p.fetchTorrServer(ctx, s.Hash, upstreamName)
			if err != nil {
				return nil, "", err
			}
		} else {
			dir, dirErr := p.sessionDir(s.ID)
			if dirErr != nil {
				return nil, "", dirErr
			}
			raw, err = p.waitFile(ctx, filepath.Join(dir, filepath.FromSlash(fileName)), 15*time.Second)
			if err != nil {
				return nil, "", err
			}
		}
		return p.rewritePlaylist(ctx, raw, s, fileName), "application/vnd.apple.mpegurl", nil
	}

	if s.SourceType == "torrent" && p.engine != nil {
		raw, err := p.fetchTorrServer(ctx, s.Hash, upstreamName)
		if err != nil {
			if errors.Is(err, torrent.ErrNotFound) {
				return nil, "", ErrSegmentNotReady
			}
			return nil, "", err
		}
		return raw, contentTypeFor(fileName), nil
	}
	dir, err := p.sessionDir(s.ID)
	if err != nil {
		return nil, "", err
	}
	raw, err := p.waitFile(ctx, filepath.Join(dir, filepath.FromSlash(fileName)), 15*time.Second)
	if err != nil {
		return nil, "", err
	}
	return raw, contentTypeFor(fileName), nil
}

// rewritePlaylist переписывает относительные ссылки плейлиста на наши URL.
func (p *Proxy) rewritePlaylist(_ context.Context, raw []byte, s *playback.Session, _ string) []byte {
	// Плейлист TorrServer ссылается на сегменты относительными путями; мы отдаём их
	// через тот же /api/v1/hls/<session>/<file> — значит, достаточно оставить имена.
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
				out.WriteString(p.withAuthAttrsForSession(line, s.Hash))
			} else {
				out.WriteString(line)
			}
			out.WriteByte('\n')
			continue
		}
		// Проксируем только относительные URI и адреса, явно принадлежащие GST
		// этой сессии. Посторонние absolute URI сохраняем без orc-токена.
		uri, local := localGSTURI(trimmed, s.Hash)
		if local {
			out.WriteString(p.withAuth(uri))
		} else {
			out.WriteString(trimmed)
		}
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

// localGSTURI преобразует только относительные URI и ссылки, явно адресующие GST
// текущей раздачи. Абсолютные посторонние URI не должны получать токен orc.
func localGSTURI(uri, hash string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || strings.HasPrefix(uri, "//") {
		return uri, false
	}
	if u.IsAbs() || u.Host != "" {
		if hash == "" {
			return uri, false
		}
		prefix := "/gst/" + hash + "/"
		if !strings.HasPrefix(u.Path, prefix) {
			return uri, false
		}
		rel := strings.TrimPrefix(u.Path, prefix)
		if !safeRelativeURIPath(rel) {
			return uri, false
		}
		if u.RawQuery != "" {
			rel += "?" + u.RawQuery
		}
		return rel, true
	}
	if hash != "" {
		prefix := "/gst/" + hash + "/"
		if strings.HasPrefix(u.Path, prefix) {
			rel := strings.TrimPrefix(u.Path, prefix)
			if !safeRelativeURIPath(rel) {
				return uri, false
			}
			if u.RawQuery != "" {
				rel += "?" + u.RawQuery
			}
			return rel, true
		}
	}
	if !safeRelativeURIPath(u.Path) {
		return uri, false
	}
	return uri, true
}

func safeRelativeURIPath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && !strings.Contains(p, `\`) &&
		path.Clean(p) == p && p != "." && p != ".." && !strings.HasPrefix(p, "../")
}

// withAuthAttrs дописывает токен к относительным URI-атрибутам.
func (p *Proxy) withAuthAttrs(line string) string {
	return p.withAuthAttrsForSession(line, "")
}

func (p *Proxy) withAuthAttrsForSession(line, hash string) string {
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
		uri := rest[:j]
		if localURI, ok := localGSTURI(uri, hash); ok {
			uri = p.withAuth(localURI)
		}
		b.WriteString(uri)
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

// waitFile ждёт появления непустого файла (ffmpeg пишет сегменты асинхронно).
func (p *Proxy) waitFile(ctx context.Context, path string, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	for {
		if p.errForSession(filepath.Base(filepath.Dir(path))) != nil {
			return nil, fmt.Errorf("поток недоступен: %w", p.errForSession(filepath.Base(filepath.Dir(path))))
		}
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return b, nil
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

func (p *Proxy) waitSegments(ctx context.Context, session string, want int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if err := p.errForSession(session); err != nil {
			return fmt.Errorf("ffmpeg: %w", err)
		}
		dir := filepath.Join(p.cacheDir, session)
		if n := countSegments(dir); n >= want || (n > 0 && playlistEnded(filepath.Join(dir, "master.m3u8"))) {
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

func playlistEnded(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if line != "" {
			return line == "#EXT-X-ENDLIST"
		}
	}
	return false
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

// LocalSource — что конвертируем (локальный файл или источник TorrServer).
type LocalSource struct {
	Path        string
	AudioIdx    int
	DurationSec float64
	StartSec    float64
}

// ffmpegArgs собирает командную строку ffmpeg для HLS (docs/06 §6.4).
// Вход читается в реальном времени, а sliding playlist и delete_segments удерживают
// на диске только настроенное окно HLSCacheSegments. Без -re ffmpeg мог бы
// обработать файл быстрее плеера, удалить начало rolling-окна и сорвать старт.
// Важно: `-force_key_frames` имеет смысл ТОЛЬКО при перекодировании — при `-c copy`
// флаги игнорируются, и границы сегментов берутся по существующим keyframe.
func (p *Proxy) ffmpegArgs(s *playback.Session, src LocalSource, dir string) []string {
	seg := p.cfg.Snapshot().Playback.SegmentSec
	args := []string{"-hide_banner", "-loglevel", "warning", "-y", "-re"}
	if src.StartSec > 0 {
		args = append(args, "-ss", strconv.FormatFloat(src.StartSec, 'f', 3, 64))
	}
	args = append(args, "-i", src.Path)

	switch s.Mode {
	case playback.ModeRemux:
		// Видео копируем, звук переводим в AAC (совместимость с UE49MU6100).
		args = append(args, "-map", "0:v:0", "-c:v", "copy")
		args = append(args, "-map", fmt.Sprintf("0:a:%d?", src.AudioIdx), "-c:a", "aac", "-ac", "2", "-b:a", "192k")
	case playback.ModeTranscode:
		args = append(args,
			"-map", "0:v:0", "-c:v", p.videoCodec(), "-preset", "veryfast", "-crf", "20",
			"-pix_fmt", "yuv420p",
			// keyframe-выравнивание: только здесь флаг имеет эффект (перекодирование включено).
			"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", seg),
			"-sc_threshold", "0",
			"-map", fmt.Sprintf("0:a:%d?", src.AudioIdx), "-c:a", "aac", "-ac", "2", "-b:a", "192k")
	}
	cacheSegments := p.cfg.Snapshot().Playback.HLSCacheSegments
	if cacheSegments < 2 || cacheSegments > 3600 {
		cacheSegments = config.Default().Playback.HLSCacheSegments
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(seg),
		"-hls_list_size", strconv.Itoa(cacheSegments),
		"-hls_delete_threshold", "1",
		"-hls_flags", "delete_segments+independent_segments",
		"-hls_segment_type", "mpegts", // TS-сегменты: у Tizen 3.0 fMP4-HLS проблемный (T-5)
		"-hls_segment_filename", filepath.Join(dir, "seg-%06d.ts"),
		filepath.Join(dir, "master.m3u8"))
	return args
}

func (p *Proxy) videoCodec() string {
	switch strings.ToLower(p.cfg.FFmpeg.H264Encoder) {
	case "libx264", "h264_qsv", "h264_nvenc":
		return p.cfg.FFmpeg.H264Encoder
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
