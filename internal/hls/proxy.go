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
}

// New создаёт прокси. cacheDir — data/cache/hls.
func New(cfg *config.Config, engine torrent.Engine, reg *playback.Registry, sup *execx.Supervisor, lg *log.Logger, cacheDir string) *Proxy {
	return &Proxy{
		cfg: cfg, engine: engine, reg: reg, lg: lg, sup: sup,
		cacheDir: cacheDir, procs: map[string]*execx.Process{}, errs: map[string]error{},
	}
}

// AuthQuery — «?token=<токен>» для URL, которые открывает AVPlay, либо пустая строка,
// когда авторизация выключена. Публичная, потому что тот же суффикс нужен API
// (StreamURL в ответе /play) и веб-морде (постеры).
func AuthQuery(cfg *config.Config) string {
	if cfg == nil || cfg.Auth.Disabled {
		return ""
	}
	// Токен читаем под блокировкой конфига: его меняет ротация (config.RotateToken),
	// и чтение без блокировки — гонка данных (ревью 4/8/9).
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
	// Токен добавляем только к относительным ссылкам. Абсолютный URI (например,
	// #EXT-X-KEY на внешний CDN) остаётся как есть: иначе токен orc уходит
	// третьему лицу (ревью 6 §3 / 10 §10-05 — сверено в rev/2.md, X-5).
	if isAbsoluteURI(uri) {
		return uri
	}
	if strings.Contains(uri, "?") {
		return uri + "&" + strings.TrimPrefix(q, "?")
	}
	return uri + q
}

// isAbsoluteURI — ссылка на внешний ресурс (http:// или https://).
func isAbsoluteURI(uri string) bool {
	low := strings.ToLower(strings.TrimSpace(uri))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

// BaseURL собирает базовый адрес HLS для ТВ: http://<IP ПК>:8001/api/v1/hls/<session>/.
func (p *Proxy) BaseURL(host string, session string) string {
	return fmt.Sprintf("http://%s:%d/api/v1/hls/%s/", host, p.cfg.HTTP.HLSPort, session)
}

// Start готовит сессию: для torrent+remux/transcode достаточно TorrServer,
// для локального файла запускаем ffmpeg (ремукс или транскод).
func (p *Proxy) Start(ctx context.Context, s *playback.Session, src LocalSource) error {
	dir := filepath.Join(p.cacheDir, s.ID)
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
	// Одновременных перекодировок — не больше ffmpeg.maxConcurrent (docs/06 §15).
	if err := p.checkConcurrency(); err != nil {
		return err
	}
	args := p.ffmpegArgs(s, src, dir)
	if p.lg != nil {
		p.lg.Info("запускаю ffmpeg для HLS", "session", s.ID, "mode", s.Mode)
	}
	proc, err := p.sup.Start(ctx, execx.Cmd{
		Name: "ffmpeg",
		// Ключ — по сессии: у каждой HLS-сессии свой ffmpeg (раньше все сессии
		// делили ключ «ffmpeg», и вторая получала «ffmpeg уже запущен»).
		Key:     s.ID,
		Path:    p.cfg.Resolve(p.cfg.FFmpeg.Path),
		Args:    args,
		Dir:     p.cfg.BaseDir(),
		LogPath: filepath.Join(p.cfg.Resolve(p.cfg.Log.Dir), "ffmpeg-"+s.ID+".log"),
	})
	if err != nil {
		return fmt.Errorf("не удалось запустить ffmpeg: %w", err)
	}
	p.mu.Lock()
	p.procs[s.ID] = proc
	p.mu.Unlock()
	go func() {
		<-proc.Done()
		if err := proc.ExitErr(); err != nil {
			p.mu.Lock()
			p.errs[s.ID] = err
			p.mu.Unlock()
			if p.lg != nil {
				p.lg.Error("ffmpeg завершился с ошибкой", "session", s.ID, "err", err.Error())
			}
		}
	}()
	// Ждём первых двух сегментов: до этого сессия не «прогрета» (docs/06 §6.5).
	if err := p.waitSegments(ctx, s.ID, 2, time.Duration(p.cfg.Playback.PlayTimeoutSec)*time.Second); err != nil {
		// Неудачный старт: гасим ffmpeg. Иначе он остаётся жить, занимает слот
		// в супервизоре, и следующая сессия получает «ffmpeg уже запущен»
		// (ревью 6 §4 / 10 §10-06, rev/2.md X-7).
		p.stopProcess(s.ID)
		return err
	}
	return nil
}

// checkConcurrency — не больше ffmpeg.maxConcurrent одновременных сессий
// (docs/06 §15: ограничитель перекодировки, чтобы не положить ПК).
func (p *Proxy) checkConcurrency() error {
	limit := p.cfg.FFmpeg.MaxConcurrent
	if limit <= 0 {
		return nil
	}
	p.mu.Lock()
	running := 0
	for _, proc := range p.procs {
		if proc != nil && proc.Running() {
			running++
		}
	}
	p.mu.Unlock()
	if running >= limit {
		return fmt.Errorf("hls: достигнут лимит одновременных перекодировок (%d) — дождитесь окончания текущей", limit)
	}
	return nil
}

// stopProcess гасит ffmpeg сессии и убирает его из реестра.
func (p *Proxy) stopProcess(session string) {
	p.mu.Lock()
	proc := p.procs[session]
	delete(p.procs, session)
	p.mu.Unlock()
	if proc != nil {
		_ = proc.Stop(3 * time.Second)
	}
}

// Stop завершает сессию: останавливает ffmpeg, чистит кэш сессии.
func (p *Proxy) Stop(session string) {
	p.stopProcess(session)
	p.mu.Lock()
	delete(p.errs, session)
	p.mu.Unlock()
	dir := filepath.Join(p.cacheDir, session)
	// Страховка от path traversal: удалять можно только внутри cacheDir. Идентификатор
	// сессии приходит из URL (см. validSessionID в internal/api/h_media.go), а Join+Clean
	// превращают «../..» в путь выше кэша — os.RemoveAll снёс бы каталог данных.
	if !withinDir(p.cacheDir, dir) {
		if p.lg != nil {
			p.lg.Warn("пропущена очистка кэша сессии: путь вне каталога кэша", "session", session, "dir", dir)
		}
		return
	}
	if err := os.RemoveAll(dir); err != nil && p.lg != nil {
		p.lg.Warn("не удалось удалить кэш сессии", "session", session, "err", err.Error())
	}
}

// withinDir — лежит ли путь p внутри каталога dir: без выхода наверх, без абсолютных
// путей и без совпадения с самим dir.
func withinDir(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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
	path := filepath.Join(p.cacheDir, s.ID, "master.m3u8")
	b, err := p.waitFile(ctx, path, time.Duration(p.cfg.Playback.PlayTimeoutSec)*time.Second)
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
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return nil, "", errors.New("некорректное имя файла")
	}
	// Вариант-плейлист (video.m3u8 / subs/*.m3u8) от TorrServer — переписываем на наши URL.
	if strings.HasSuffix(name, ".m3u8") {
		var raw []byte
		var err error
		if s.SourceType == "torrent" && p.engine != nil {
			raw, err = p.fetchTorrServer(ctx, s.Hash, name)
			if err != nil {
				return nil, "", err
			}
		} else {
			raw, err = p.waitFile(ctx, filepath.Join(p.cacheDir, s.ID, name), 15*time.Second)
			if err != nil {
				return nil, "", err
			}
		}
		return p.rewritePlaylist(ctx, raw, s, name), "application/vnd.apple.mpegurl", nil
	}

	if s.SourceType == "torrent" && p.engine != nil {
		raw, err := p.fetchTorrServer(ctx, s.Hash, name)
		if err != nil {
			if errors.Is(err, torrent.ErrNotFound) {
				return nil, "", ErrSegmentNotReady
			}
			return nil, "", err
		}
		return raw, contentTypeFor(name), nil
	}
	raw, err := p.waitFile(ctx, filepath.Join(p.cacheDir, s.ID, filepath.Base(name)), 15*time.Second)
	if err != nil {
		return nil, "", err
	}
	return raw, contentTypeFor(name), nil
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
				out.WriteString(p.withAuthAttrs(line))
			} else {
				out.WriteString(line)
			}
			out.WriteByte('\n')
			continue
		}
		// Строка-URI: убираем возможные абсолютные адреса TorrServer (127.0.0.1:8090) —
		// ТВ не имеет права ходить куда-либо, кроме orc (docs/05 §2).
		uri := trimmed
		if i := strings.Index(uri, "/gst/"); i >= 0 {
			uri = uri[i+len("/gst/"):]
			if j := strings.Index(uri, "/"); j >= 0 {
				uri = uri[j+1:]
			}
		} else if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
			if j := strings.LastIndex(uri, "/"); j >= 0 {
				uri = uri[j+1:]
			}
		}
		out.WriteString(p.withAuth(uri))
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

// withAuthAttrs дописывает токен в значения URI="…" внутри строки-тега плейлиста
// (#EXT-X-MAP / #EXT-X-KEY / #EXT-X-MEDIA). Остальной текст строки не меняется.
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
		b.WriteString(p.withAuth(rest[:j]))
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
		if n := countSegments(filepath.Join(p.cacheDir, session)); n >= want {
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
// Важно: `-force_key_frames` имеет смысл ТОЛЬКО при перекодировании — при `-c copy`
// флаги игнорируются, и границы сегментов берутся по существующим keyframe.
func (p *Proxy) ffmpegArgs(s *playback.Session, src LocalSource, dir string) []string {
	seg := p.cfg.Playback.SegmentSec
	args := []string{"-hide_banner", "-loglevel", "warning", "-y"}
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
	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(seg),
		"-hls_playlist_type", "event",
		"-hls_flags", "independent_segments",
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
