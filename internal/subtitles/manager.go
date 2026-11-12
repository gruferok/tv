package subtitles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/log"
)

const (
	// maxSidecarBytes ограничивает размер внешнего файла субтитров (32 МБ),
	// чтобы повреждённый или подменённый бинарный файл не выел память при парсинге.
	maxSidecarBytes = 32 << 20
	// langSniffBytes — сколько байтов читаем из начала sidecar без языкового суффикса
	// для эвристики кириллицы.
	langSniffBytes = 8192
	// defaultExtractTimeout — потолок ожидания разового извлечения дорожки через ffmpeg.
	defaultExtractTimeout = 45 * time.Second
)

// ErrSymlink — попытка подсунуть символьную ссылку вместо файла субтитров.
var ErrSymlink = errors.New("символьные ссылки для субтитров запрещены")

// ErrUnsupportedFormat — формат субтитров не является текстовым.
var ErrUnsupportedFormat = errors.New("неподдерживаемый формат субтитров")

// Track описывает одну внешнюю или встроенную дорожку субтитров
// (Format: vtt|srt|ass|ssa|subrip|mov_text|text; Source: file|embedded;
// StreamIndex: индекс потока ffprobe или -1 для внешних файлов).
type Track struct {
	Lang         string
	Title        string
	Format       string
	Source       string
	Path         string
	StreamIndex  int
	SourceHash   string
	FileID       int
	FileSize     int64
	Forced       bool
	Default      bool
	InputHeaders []string
}

// Manager управляет обнаружением, конвертацией и дисковым кэшем WebVTT (data/subtitles/<hash>.vtt).
type Manager struct {
	cfg            *config.Config
	cacheDir       string
	lg             *log.Logger
	extractTimeout time.Duration

	mu       sync.Mutex
	lastHash map[string]string
}

// NewManager создаёт менеджер субтитров. Если cacheDir пуст и у cfg задан Path,
// используется <baseDir>/data/subtitles.
func NewManager(cfg *config.Config, cacheDir string, lg *log.Logger) *Manager {
	if cacheDir == "" {
		snap := cfg.Snapshot()
		if snap != nil && snap.Path != "" {
			cacheDir = cfg.Resolve(filepath.Join("data", "subtitles"))
		} else {
			cacheDir = filepath.Join(os.TempDir(), "orc-subtitles-cache")
		}
	}
	return &Manager{
		cfg:            cfg,
		cacheDir:       cacheDir,
		lg:             lg,
		extractTimeout: defaultExtractTimeout,
		lastHash:       make(map[string]string),
	}
}

// CacheDir возвращает рабочий каталог кэша WebVTT.
func (m *Manager) CacheDir() string { return m.cacheDir }

// SetExtractTimeout переопределяет таймаут вызова ffmpeg (для тестов).
func (m *Manager) SetExtractTimeout(d time.Duration) {
	if d > 0 {
		m.extractTimeout = d
	}
}

// IsTextSubtitleCodec проверяет, является ли кодек ffprobe текстовыми субтитрами,
// пригодными для конвертации в WebVTT (растровые PGS/VobSub/DVB отбрасываются).
func IsTextSubtitleCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "subrip", "srt", "ass", "ssa", "webvtt", "vtt", "mov_text", "text", "utf8":
		return true
	default:
		return false
	}
}

// CanonicalSubtitleFormat приводит имя расширения или кодека к каноническому формату.
func CanonicalSubtitleFormat(raw string) string {
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), ".") {
	case "vtt", "webvtt":
		return "vtt"
	case "ass":
		return "ass"
	case "ssa":
		return "ssa"
	case "srt", "subrip", "mov_text", "text", "utf8":
		return "srt"
	default:
		return ""
	}
}

// DiscoverSidecars ищет внешние файлы субтитров рядом с локальным видеофайлом:
// <videoBase>.<ext> и <videoBase>.<lang>.<ext> (.vtt, .srt, .ass, .ssa без учёта регистра).
// Символьные ссылки и файлы вне разрешённых корней (allowed != nil && !allowed(path)) пропускаются.
func (m *Manager) DiscoverSidecars(videoPath string, allowed func(string) bool) ([]Track, error) {
	if strings.TrimSpace(videoPath) == "" {
		return nil, nil
	}
	cleanVideo := filepath.Clean(videoPath)
	dir := filepath.Dir(cleanVideo)
	videoExt := filepath.Ext(cleanVideo)
	videoBase := strings.TrimSuffix(filepath.Base(cleanVideo), videoExt)
	if videoBase == "" {
		return nil, nil
	}
	videoBaseFold := strings.ToLower(videoBase)

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	type candidate struct {
		track Track
		prio  int
		name  string
	}
	var cands []candidate

	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := ent.Name()
		ext := strings.ToLower(filepath.Ext(name))
		prio, ok := sidecarExtPriority(ext)
		if !ok {
			continue
		}
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		stemFold := strings.ToLower(stem)

		var rawSuffix string
		switch {
		case stemFold == videoBaseFold:
			rawSuffix = ""
		case strings.HasPrefix(stemFold, videoBaseFold+"."):
			rawSuffix = stem[len(videoBase)+1:]
		default:
			continue
		}

		fullPath := filepath.Join(dir, name)
		fi, err := os.Lstat(fullPath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Size() > maxSidecarBytes {
			continue
		}
		resolved, err := filepath.EvalSymlinks(fullPath)
		if err != nil {
			continue
		}
		if allowed != nil && (!allowed(fullPath) || !allowed(resolved)) {
			continue
		}

		forced := containsWordFold(rawSuffix, "forced") || containsWordFold(rawSuffix, "force")
		var lang string
		if strings.TrimSpace(rawSuffix) == "" {
			lang = sniffFileLang(resolved)
		} else {
			lang = NormalizeLang(rawSuffix)
			if BaseLang(lang) == "und" {
				if sniff := sniffFileLang(resolved); sniff != "und" {
					if forced {
						lang = sniff + "-forced"
					} else {
						lang = sniff
					}
				}
			}
		}

		format := CanonicalSubtitleFormat(ext)
		cands = append(cands, candidate{
			track: Track{
				Lang:        lang,
				Format:      format,
				Source:      "file",
				Path:        resolved,
				StreamIndex: -1,
				Forced:      forced,
			},
			prio: prio,
			name: strings.ToLower(name),
		})
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].prio != cands[j].prio {
			return cands[i].prio < cands[j].prio
		}
		return cands[i].name < cands[j].name
	})

	out := make([]Track, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.track)
	}
	return out, nil
}

func sidecarExtPriority(ext string) (int, bool) {
	switch ext {
	case ".vtt":
		return 1, true
	case ".srt":
		return 2, true
	case ".ass":
		return 3, true
	case ".ssa":
		return 4, true
	default:
		return 0, false
	}
}

func sniffFileLang(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "und"
	}
	defer f.Close()
	buf := make([]byte, langSniffBytes)
	n, _ := f.Read(buf)
	if n <= 0 {
		return "und"
	}
	return DetectTextLang(ToUTF8(buf[:n]))
}

// FinalizeTracks выстраивает приоритет дорожек (внешние файлы выше встроенных, docs/06 §11),
// присваивает уникальные коды языка (ru, ru-forced, ru-2), формирует заголовки и выставляет Default.
func FinalizeTracks(tracks []Track, preferredLang string) []Track {
	if len(tracks) == 0 {
		return nil
	}
	ordered := make([]Track, 0, len(tracks))
	for _, tr := range tracks {
		if tr.Source == "file" {
			ordered = append(ordered, tr)
		}
	}
	for _, tr := range tracks {
		if tr.Source != "file" {
			ordered = append(ordered, tr)
		}
	}

	used := make(map[string]int, len(ordered))
	containerDefaultIdx := -1

	for i := range ordered {
		tr := &ordered[i]
		if tr.Default && !tr.Forced && containerDefaultIdx < 0 {
			containerDefaultIdx = i
		}
		tr.Default = false

		norm := NormalizeLang(tr.Lang)
		if tr.Forced && !strings.Contains(norm, "-forced") {
			norm = BaseLang(norm) + "-forced"
		}
		code := norm
		if used[code] > 0 {
			seq := used[code] + 1
			for {
				cand := fmt.Sprintf("%s-%d", norm, seq)
				if used[cand] == 0 {
					code = cand
					break
				}
				seq++
			}
		}
		used[norm]++
		if code != norm {
			used[code]++
		}
		tr.Lang = code
		tr.Title = LangTitle(tr.Lang, tr.Title, tr.Format, tr.Source == "file", tr.Forced)
	}

	pref := strings.TrimSpace(preferredLang)
	if strings.EqualFold(pref, "off") || strings.EqualFold(pref, "none") {
		return ordered
	}

	best := -1
	if pref != "" {
		want := NormalizeLang(pref)
		wantBase := BaseLang(want)
		for i, tr := range ordered {
			if tr.Lang == want {
				best = i
				break
			}
		}
		if best < 0 {
			for i, tr := range ordered {
				if BaseLang(tr.Lang) == wantBase && !tr.Forced {
					best = i
					break
				}
			}
		}
		if best < 0 {
			for i, tr := range ordered {
				if BaseLang(tr.Lang) == wantBase {
					best = i
					break
				}
			}
		}
	}

	if best < 0 {
		// По умолчанию предпочитаем русскую нефорсированную дорожку (внешние уже стоят в начале среза).
		for i, tr := range ordered {
			if BaseLang(tr.Lang) == "ru" && !tr.Forced {
				best = i
				break
			}
		}
	}
	if best < 0 && containerDefaultIdx >= 0 {
		best = containerDefaultIdx
	}
	if best < 0 {
		for i, tr := range ordered {
			if !tr.Forced {
				best = i
				break
			}
		}
	}
	if best < 0 {
		best = 0
	}
	ordered[best].Default = true
	return ordered
}

// MatchTrack ищет дорожку в сессии по сегменту языка из URL (/ru, /ru.vtt, /rus, /ru-forced).
func MatchTrack(tracks []Track, rawLang string) (Track, bool) {
	if len(tracks) == 0 {
		return Track{}, false
	}
	trimmed := strings.TrimSpace(rawLang)
	if trimmed == "" || strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return Track{}, false
	}
	want := NormalizeLang(trimmed)
	for _, tr := range tracks {
		if tr.Lang == want {
			return tr, true
		}
	}
	// Если запросили канонический язык без суффикса ("rus" -> "ru"), а единственная русская
	// дорожка в сессии имеет суффикс (например, "ru-forced"), отдаём её как fallback.
	if !strings.Contains(want, "-") {
		for _, tr := range tracks {
			if BaseLang(tr.Lang) == want {
				return tr, true
			}
		}
	}
	return Track{}, false
}

// Materialize гарантирует наличие актуального WebVTT-файла в data/subtitles/<hash>.vtt
// и возвращает путь к нему на диске. При изменении mtime или размера исходного файла
// ключ кэша автоматически меняется, а прежний .vtt удаляется.
func (m *Manager) Materialize(ctx context.Context, tr Track) (string, error) {
	logicalKey, cacheHash, err := m.cacheIdentity(tr)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(m.cacheDir, 0o755); err != nil {
		return "", fmt.Errorf("создать каталог кэша субтитров: %w", err)
	}
	cachePath := filepath.Join(m.cacheDir, cacheHash+".vtt")

	if fi, err := os.Stat(cachePath); err == nil && fi.Mode().IsRegular() && fi.Size() >= 6 {
		m.rememberHash(logicalKey, cachePath)
		return cachePath, nil
	}

	var vttText string
	switch tr.Source {
	case "file":
		raw, err := readRegularNoSymlink(tr.Path, maxSidecarBytes)
		if err != nil {
			return "", err
		}
		vttText, _ = ConvertToVTT(tr.Format, raw)
	case "embedded":
		raw, extFmt, err := m.extractEmbedded(ctx, tr)
		if err != nil {
			return "", err
		}
		vttText, _ = ConvertToVTT(extFmt, raw)
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedFormat, tr.Source)
	}

	if err := writeFileAtomic(m.cacheDir, cachePath, []byte(vttText)); err != nil {
		return "", err
	}
	m.rememberHash(logicalKey, cachePath)
	return cachePath, nil
}

// ReadCues материализует WebVTT в кэше и разбирает его в срез Cue.
func (m *Manager) ReadCues(ctx context.Context, tr Track) (string, []Cue, error) {
	vttPath, err := m.Materialize(ctx, tr)
	if err != nil {
		return "", nil, err
	}
	raw, err := os.ReadFile(vttPath)
	if err != nil {
		return "", nil, err
	}
	return vttPath, ParseVTT(string(raw)), nil
}

func (m *Manager) rememberHash(logicalKey, cachePath string) {
	m.mu.Lock()
	prev := m.lastHash[logicalKey]
	m.lastHash[logicalKey] = cachePath
	m.mu.Unlock()
	if prev != "" && prev != cachePath {
		_ = os.Remove(prev)
	}
}

func (m *Manager) cacheIdentity(tr Track) (logicalKey, hashHex string, err error) {
	const cacheSchema = "v1"
	switch tr.Source {
	case "file":
		fi, resolved, err := statNoSymlink(tr.Path)
		if err != nil {
			return "", "", err
		}
		logicalKey = "file|" + resolved
		rawKey := fmt.Sprintf("%s|file|%s|%d|%d", cacheSchema, resolved, fi.Size(), fi.ModTime().UTC().UnixNano())
		sum := sha256.Sum256([]byte(rawKey))
		return logicalKey, hex.EncodeToString(sum[:]), nil

	case "embedded":
		if tr.StreamIndex < 0 {
			return "", "", errors.New("некорректный индекс встроенного потока субтитров")
		}
		if isHTTPURL(tr.Path) {
			idPart := tr.SourceHash
			if idPart == "" {
				idPart = tr.Path
			}
			logicalKey = fmt.Sprintf("torrent|%s|%d|%d", idPart, tr.FileID, tr.StreamIndex)
			rawKey := fmt.Sprintf("%s|torrent|%s|%d|%d|%d|%s", cacheSchema, idPart, tr.FileID, tr.FileSize, tr.StreamIndex, tr.Format)
			sum := sha256.Sum256([]byte(rawKey))
			return logicalKey, hex.EncodeToString(sum[:]), nil
		}
		fi, resolved, err := statNoSymlink(tr.Path)
		if err != nil {
			return "", "", err
		}
		logicalKey = fmt.Sprintf("embedded|%s|%d", resolved, tr.StreamIndex)
		rawKey := fmt.Sprintf("%s|embedded|%s|%d|%d|%d|%s", cacheSchema, resolved, fi.Size(), fi.ModTime().UTC().UnixNano(), tr.StreamIndex, tr.Format)
		sum := sha256.Sum256([]byte(rawKey))
		return logicalKey, hex.EncodeToString(sum[:]), nil

	default:
		return "", "", fmt.Errorf("%w: %s", ErrUnsupportedFormat, tr.Source)
	}
}

func (m *Manager) extractEmbedded(ctx context.Context, tr Track) ([]byte, string, error) {
	bin, err := m.resolveFFmpeg()
	if err != nil {
		return nil, "", err
	}
	targetFmt := "srt"
	switch CanonicalSubtitleFormat(tr.Format) {
	case "ass", "ssa":
		targetFmt = "ass"
	case "vtt":
		targetFmt = "webvtt"
	}

	if err := os.MkdirAll(m.cacheDir, 0o755); err != nil {
		return nil, "", err
	}
	tmpOut, err := os.CreateTemp(m.cacheDir, ".extract-*."+targetFmt)
	if err != nil {
		return nil, "", err
	}
	tmpOutPath := tmpOut.Name()
	_ = tmpOut.Close()
	defer os.Remove(tmpOutPath)

	timeout := m.extractTimeout
	if timeout <= 0 {
		timeout = defaultExtractTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var args []string
	args = append(args, "-nostdin", "-hide_banner", "-loglevel", "error", "-y")
	if isHTTPURL(tr.Path) && len(tr.InputHeaders) > 0 {
		args = append(args, "-headers", formatHeaders(tr.InputHeaders))
	}
	args = append(args,
		"-i", tr.Path,
		"-map", "0:"+strconv.Itoa(tr.StreamIndex),
		"-vn", "-an",
		"-f", targetFmt,
		tmpOutPath,
	)

	var stderr bytes.Buffer
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, "", fmt.Errorf("ffmpeg извлечение субтитров: %w (%s)", err, msg)
		}
		return nil, "", fmt.Errorf("ffmpeg извлечение субтитров: %w", err)
	}
	raw, err := os.ReadFile(tmpOutPath)
	if err != nil {
		return nil, "", err
	}
	if len(raw) > maxSidecarBytes {
		raw = raw[:maxSidecarBytes]
	}
	return raw, targetFmt, nil
}

func (m *Manager) resolveFFmpeg() (string, error) {
	if snap := m.cfg.Snapshot(); snap != nil && snap.FFmpeg.Path != "" {
		cand := m.cfg.Resolve(snap.FFmpeg.Path)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p, nil
	}
	return "", errors.New("не найден исполняемый файл ffmpeg для извлечения встроенных субтитров")
}

func formatHeaders(headers []string) string {
	var clean []string
	for _, h := range headers {
		t := strings.TrimSpace(h)
		if t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return strings.Join(clean, "\r\n") + "\r\n"
}

func isHTTPURL(p string) bool {
	low := strings.ToLower(strings.TrimSpace(p))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

func statNoSymlink(path string) (os.FileInfo, string, error) {
	clean := filepath.Clean(path)
	fi, err := os.Lstat(clean)
	if err != nil {
		return nil, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, "", ErrSymlink
	}
	if !fi.Mode().IsRegular() {
		return nil, "", errors.New("путь субтитров не является обычным файлом")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil, "", err
	}
	if resolved != clean {
		// Промежуточный каталог оказался симлинком: проверяем целевой файл повторно.
		rfi, err := os.Lstat(resolved)
		if err != nil {
			return nil, "", err
		}
		if rfi.Mode()&os.ModeSymlink != 0 || !rfi.Mode().IsRegular() {
			return nil, "", ErrSymlink
		}
		fi = rfi
	}
	return fi, resolved, nil
}

func readRegularNoSymlink(path string, limit int64) ([]byte, error) {
	fi, resolved, err := statNoSymlink(path)
	if err != nil {
		return nil, err
	}
	if limit > 0 && fi.Size() > limit {
		return nil, fmt.Errorf("файл субтитров превышает лимит %d байт", limit)
	}
	return os.ReadFile(resolved)
}

func writeFileAtomic(dir, target string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".vtt-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	ok = true
	return nil
}
