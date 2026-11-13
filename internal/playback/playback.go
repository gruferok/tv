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
	"orc/internal/subtitles"
	"orc/internal/torrent"
)

// Mode — режим воспроизведения.
const (
	ModeDirect    = "direct"
	ModeRemux     = "remux"
	ModeTranscode = "transcode"
)

// Пресеты качества из настроек ТВ-клиента (client/js/views/settings.js, #29).
const (
	QualityAuto   = "auto"
	QualityUp1080 = "up1080"
	QualityUp4K   = "up4k"
	QualitySave   = "save"

	savePresetBitrateKbps = 20_000
)

// ErrFileNotFound — явно запрошенный fileId отсутствует в списке файлов раздачи (#21).
var ErrFileNotFound = errors.New("файл раздачи не найден")

// Source — то, что просит клиент (плюс обогащение видеопотока из ffprobe на время расчёта плана).
type Source struct {
	Type               string  `json:"type"` // torrent | file | online
	Hash               string  `json:"hash,omitempty"`
	FileID             int     `json:"fileId,omitempty"`
	MediaID            string  `json:"id,omitempty"`
	URL                string  `json:"url,omitempty"`
	BrowserID          string  `json:"browserId,omitempty"`
	AudioIdx           int     `json:"audioIdx,omitempty"`
	SubsLang           string  `json:"subsLang,omitempty"`
	StartSec           float64 `json:"startPositionSec,omitempty"`
	ForceMode          string  `json:"forceMode,omitempty"`
	Quality            string  `json:"quality,omitempty"`
	VProfile           string  `json:"-"`
	PixFmt             string  `json:"-"`
	VLevel             int     `json:"-"`
	VCodecTag          string  `json:"-"`
	DVProfile          int     `json:"-"`
	DVBLSignalCompatID int     `json:"-"`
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
	/* MaxHeight/MaxBitrateKbps — ограничения, которые транскод ОБЯЗАН применить
	   (docs/05 §3): 1080p и бюджет канала. Без них режим transcode был
	   самоцелью: ffmpeg копировал исходное разрешение и CRF-качество, и файл
	   100 Мбит/с после «перекодирования» всё равно не влезал в 63 Мбит/с
	   (ревью 2026-10-29, C14). 0 — ограничения нет. */
	MaxHeight      int                          `json:"maxHeight,omitempty"`
	MaxBitrateKbps int                          `json:"maxBitrateKbps,omitempty"`
	HDRToSDR       bool                         `json:"hdrToSdr,omitempty"`
	FileSize       int64                        `json:"-"`
	Subtitles      []torrent.SubtitleStreamInfo `json:"-"`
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
	if s.SourceType == "online" {
		if s.OnlineURL != "" {
			return "o:" + s.OnlineURL
		}
		if s.SourceID != "" {
			return "o:" + s.SourceID
		}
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

// isHDR сообщает, что поток в расширенном динамическом диапазоне. HLG
// (arib-std-b67) — такой же HDR для панели: тонемап нужен и ему.
func isHDR(hdr string) bool {
	switch strings.ToLower(strings.TrimSpace(hdr)) {
	case "hdr10", "hdr", "hlg", "smpte2084", "arib-std-b67":
		return true
	}
	return false
}

// transcodeMaxHeight — потолок разрешения для транскода (docs/06 §5.2:
// «scale до 1080p»). 4K→1080p — единственный способ уложить перекодирование
// в реальное время на CPU без NVENC/QSV.
const transcodeMaxHeight = 1080

// ErrUnsupported — ТВ не сыграет этот файл ни в одном режиме.
var ErrUnsupported = errors.New("формат не поддерживается телевизором")

// LiftSource поднимает минимальный режим по входному запросу Source (forceMode).
func (r *Resolver) LiftSource(src Source, mode string) {
	if r == nil || modeRank(mode) < 0 {
		return
	}
	var key string
	if src.Type == "online" {
		if strings.TrimSpace(src.URL) != "" {
			key = "o:" + strings.TrimSpace(src.URL)
		} else if strings.TrimSpace(src.BrowserID) != "" {
			key = "o:" + strings.TrimSpace(src.BrowserID)
		}
	} else if src.Hash != "" && src.FileID > 0 {
		key = "t:" + strings.ToLower(src.Hash) + ":" + itoa(src.FileID)
	} else if src.MediaID != "" {
		key = "f:" + src.MediaID
	}
	if key != "" {
		r.Lift(key, mode)
	}
}

// PlanOnline выбирает режим воспроизведения для онлайн-потока, извлечённого фоновым Chrome (docs/08 §5, ADR-12).
// Онлайн-потоки всегда отдаются ТВ через наш HLS-прокси на :8001 (AVPlay не передаёт Referer/Cookie
// и не должен ходить во внешнюю сеть напрямую по ADR-12): по умолчанию используется лёгкий remux
// (-c:v copy -c:a aac), а при превышении бюджета канала, пресете up1080/save или forceMode=transcode — transcode.
func (r *Resolver) PlanOnline(_ context.Context, streamKind string, width, height, bitrateKbps int, durationSec float64, srcReq Source) (Plan, error) {
	onlineKey := ""
	if strings.TrimSpace(srcReq.URL) != "" {
		onlineKey = "o:" + strings.TrimSpace(srcReq.URL)
	} else if strings.TrimSpace(srcReq.BrowserID) != "" {
		onlineKey = "o:" + strings.TrimSpace(srcReq.BrowserID)
	}
	if srcReq.ForceMode != "" && modeRank(srcReq.ForceMode) > 0 && onlineKey != "" {
		r.Lift(onlineKey, srcReq.ForceMode)
	}

	profile := r.Profile()
	plan := Plan{
		Mode:     ModeRemux,
		Reason:   "онлайн-поток (" + strings.ToLower(strings.TrimSpace(streamKind)) + ") через HLS-ремукс orc",
		Duration: durationSec,
		StartSec: srcReq.StartSec,
		AudioIdx: srcReq.AudioIdx,
		ACodec:   "aac",
	}

	budgetKbps := profile.Video.MaxBitrateMbps * 1000
	q := strings.ToLower(strings.TrimSpace(srcReq.Quality))
	switch {
	case q == QualitySave:
		plan.Mode = ModeTranscode
		plan.Reason = "пресет экономии трафика (save)"
	case q == QualityUp1080 && (height > 1080 || width > 1920):
		plan.Mode = ModeTranscode
		plan.Reason = "пресет до 1080p (up1080)"
	case budgetKbps > 0 && bitrateKbps > budgetKbps:
		plan.Mode = ModeTranscode
		plan.Reason = "битрейт онлайн-потока выше бюджета канала ТВ"
	}

	if onlineKey != "" {
		if lifted := r.lifted(onlineKey); lifted != "" && modeRank(lifted) > modeRank(plan.Mode) {
			plan.Mode = lifted
			plan.Reason += "; режим поднят после switch_mode → " + lifted
		}
	}
	r.applyTranscodeLimits(&plan, store.MediaSource{Width: width, Height: height, BitrateKbps: bitrateKbps}, srcReq)
	return plan, nil
}

// PlanFile решает режим для файла с известными характеристиками.
// durationSec — длительность из каталога (у media_source длительности нет: она хранится в media_item).
//
// Решение принимается по характеристикам файла, а затем поднимается до уже
// известного «пола» источника (см. applyLift): повторный /play после switch_mode
// обязан вернуть тот же или более тяжёлый режим, иначе клиент зацикливается.
func (r *Resolver) PlanFile(ctx context.Context, src store.MediaSource, durationSec float64, srcReq Source) (Plan, error) {
	if srcReq.ForceMode != "" && modeRank(srcReq.ForceMode) > 0 {
		r.Lift(sourceKeyMedia(src), srcReq.ForceMode)
	}
	plan, err := r.planFile(ctx, src, durationSec, srcReq)
	if err != nil {
		return plan, err
	}
	r.applyLift(&plan, src)
	// Ограничения навешиваются ПОСЛЕ подъёма режима: lift может превратить
	// direct в transcode (switch_mode по heartbeat или forceMode), и тогда ffmpeg
	// обязан получить -maxrate и потолок 1080p.
	r.applyTranscodeLimits(&plan, src, srcReq)
	return plan, nil
}

// applyTranscodeLimits заполняет ограничения перекодирования.
// Битрейт режем ВСЕГДА при transcode, даже если исходный поток в бюджет
// влезал: CRF сам по себе не гарантирует пики. Разрешение — до 1080p
// (docs/06 §5.2): 4K на CPU этого ПК не тянет в реальном времени, и
// «перекодировали в 4K» означало буферизацию вместо снижения требований.
func (r *Resolver) applyTranscodeLimits(plan *Plan, src store.MediaSource, srcReq Source) {
	if plan.Mode != ModeTranscode {
		return
	}
	if plan.MaxBitrateKbps == 0 {
		if budget := r.Profile().Video.MaxBitrateMbps * 1000; budget > 0 {
			plan.MaxBitrateKbps = budget
		} else if src.BitrateKbps > 0 {
			// Бюджет не задан — хотя бы не раздувать поток выше исходного.
			plan.MaxBitrateKbps = src.BitrateKbps
		}
	}
	if strings.EqualFold(strings.TrimSpace(srcReq.Quality), QualitySave) {
		if plan.MaxBitrateKbps == 0 || plan.MaxBitrateKbps > savePresetBitrateKbps {
			plan.MaxBitrateKbps = savePresetBitrateKbps
		}
	}
	if plan.MaxHeight == 0 {
		plan.MaxHeight = transcodeMaxHeight
	}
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

	if container == "" {
		container = "mkv" // контейнер неизвестен: считаем MKV (самый частый случай торрентов)
	}
	// Режим собирается из ВСЕХ ограничений сразу и берётся самый строгий.
	// Раньше ветка «HEVC в неподдерживаемом контейнере» возвращала remux до
	// проверок битрейта и HDR, и файл на 100 Мбит/с с HDR10 уезжал в ремукс,
	// который не снижает ни битрейт, ни требования к HDR (ревью 2026-10-29, C14).
	plan.Mode = ModeDirect
	var reasons []string
	want := func(mode, reason string) {
		if modeRank(mode) > modeRank(plan.Mode) {
			plan.Mode = mode
		}
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}

	videoOK := profile.VideoSupported(vcodec, container)
	streamOK, streamReason := profile.CheckVideoStream(config.VideoStreamInfo{
		Codec:              vcodec,
		Profile:            srcReq.VProfile,
		PixFmt:             srcReq.PixFmt,
		Level:              srcReq.VLevel,
		Width:              src.Width,
		Height:             src.Height,
		CodecTag:           srcReq.VCodecTag,
		DVProfile:          srcReq.DVProfile,
		DVBLSignalCompatID: srcReq.DVBLSignalCompatID,
	})
	switch {
	case vcodec == "":
		// Кодек не подтверждён (локальный скан без ffprobe): нельзя утверждать,
		// что он поддержан, но и перекодировать весь каталог вслепую нельзя.
		// Играем по контейнеру и честно пишем причину.
		if !profile.ContainerSupported(container) {
			want(ModeRemux, "кодеки видео не подтверждены, контейнер "+container+" не поддержан — перепаковка в MKV/TS")
		} else {
			want(ModeDirect, "кодеки видео не подтверждены — direct по контейнеру "+container)
		}
	case !streamOK:
		if !profile.VideoCodecSupported(vcodec) {
			// Неподдерживаемый кодек (AV1, VP9, MPEG-4…) перекодируем в H.264:
			// раньше такой файл отвергался как «формат не поддерживается», хотя
			// транскод решает задачу (ревью 2026-10-29, C14).
			want(ModeTranscode, "видео "+vcodec+"/"+container+" не поддержано — транскод в H.264")
		} else {
			// Профиль/глубина цвета/субдискретизация/уровень/Dolby Vision P5 не поддерживаются декодером ТВ.
			if !profile.ContainerSupported(container) {
				want(ModeRemux, "контейнер "+container+" не поддержан — перепаковка в MKV/TS")
			}
			want(ModeTranscode, streamReason)
		}
	case !videoOK:
		// Кодек и параметры потока ТВ понимает, а контейнер — нет (HEVC в AVI, H.264 в MPG):
		// лечится ремуксом, перекодирование не нужно.
		want(ModeRemux, "контейнер "+container+" не поддержан — перепаковка в MKV/TS")
	}

	// Звук: если дорожка не поддержана — как минимум ремукс; если и это не
	// помогает — транскод (решается ниже по битрейту/HDR).
	audioOK, certain := profile.AudioSupported(acodec)
	if acodec != "" && (!audioOK || !certain) {
		want(ModeRemux, "звук "+acodec+" не поддержан или не подтверждён (T-7) — транскод звука в AAC")
	}

	// Битрейт выше бюджета канала → транскод (иначе ТВ будет буферизовать бесконечно).
	// Считаем в кбит/с без округления и с запасом 15 % из docs/06 §5.2:
	// потоку нужен не только средний битрейт, но и пики + служебный оверхед.
	// Старое `BitrateKbps/1000 > budget` пропускало 63 400 кбит/с при бюджете
	// 63 Мбит/с как «63 Мбит/с» — то есть direct ровно на границе обрыва.
	budgetKbps := profile.Video.MaxBitrateMbps * 1000
	// Сравнение без деления: bitrate × 1.15 > budget ⇔ bitrate × 115 > budget × 100.
	// Деление на 100 отбрасывало дробную часть и пропускало поток на самой границе.
	overBudget := budgetKbps > 0 && src.BitrateKbps*115 > budgetKbps*100
	if overBudget {
		want(ModeTranscode, fmt.Sprintf("битрейт %d кбит/с выше бюджета %d Мбит/с (с запасом 15%%)", src.BitrateKbps, profile.Video.MaxBitrateMbps))
	}

	// HDR10 не подтверждён (T-6): если файл HDR, а ТВ не подтверждён — транскод в SDR.
	// Флаг HDRToSDR обязателен: без -vf tonemap ffmpeg выдаёт HDR-картинку с
	// блёклыми цветами на SDR-панели — «перекодировали», а смотреть нельзя.
	if isHDR(src.HDR) && profile.Video.HDR10 != "true" {
		plan.HDRToSDR = true
		want(ModeTranscode, "HDR10 не подтверждён на этом ТВ (тест T-6) — переводим в SDR")
	}

	// Пользовательский пресет качества из настроек ТВ (#29).
	switch strings.ToLower(strings.TrimSpace(srcReq.Quality)) {
	case QualityUp1080:
		if src.Height > 1080 || src.Width > 1920 {
			want(ModeTranscode, "пресет качества «До 1080p» — уменьшаем разрешение до 1080p")
		}
	case QualitySave:
		if src.Height > 1080 || src.Width > 1920 {
			want(ModeTranscode, "пресет качества «Экономия 20 Мбит» — уменьшаем разрешение до 1080p")
		}
		if src.BitrateKbps <= 0 || src.BitrateKbps*115 > savePresetBitrateKbps*100 {
			want(ModeTranscode, "пресет качества «Экономия 20 Мбит» — ограничиваем битрейт до 20 Мбит/с")
		}
	}

	if plan.Mode == "" {
		plan.Mode = ModeDirect
	}
	plan.Reason = strings.Join(reasons, "; ")
	if plan.Reason == "" {
		plan.Reason = "контейнер и кодеки поддержаны"
	}
	_ = ctx
	return plan, nil
}

// PlanTorrent решает режим для файла внутри раздачи: сначала спрашиваем ffprobe по файлу.
func (r *Resolver) PlanTorrent(ctx context.Context, info torrent.Info, fileID int, srcReq Source) (Plan, error) {
	fi := torrent.FileInfo{}
	if fileID > 0 {
		for _, f := range info.Files {
			if f.ID == fileID {
				fi = f
				break
			}
		}
		if fi.ID == 0 {
			return Plan{}, fmt.Errorf("%w: fileId=%d", ErrFileNotFound, fileID)
		}
	} else if len(info.Files) > 0 {
		// fileID не указан (0) — берём самый крупный видеофайл (с фолбэком на крупнейший вообще).
		for _, f := range info.Files {
			if isVideoExt(extOf(f.Path)) && f.Size > fi.Size {
				fi = f
			}
		}
		if fi.ID == 0 {
			for _, f := range info.Files {
				if f.Size > fi.Size {
					fi = f
				}
			}
		}
	}
	if fi.ID == 0 {
		return Plan{}, torrent.ErrNotReady
	}
	if r.engine != nil {
		if probed, err := r.engine.ProbeFile(ctx, info.Hash, fi.ID); err == nil {
			fi.VCodec, fi.ACodec = probed.VCodec, probed.ACodec
			fi.Width, fi.Height = probed.Width, probed.Height
			fi.BitrateKbps, fi.DurationSec = probed.BitrateKbps, probed.DurationSec
			/* HDR и профиль/глубина цвета/Dolby Vision из ffprobe: без них resolver
			   отдавал H.264 Hi10P и DV Profile 5 как direct (звук есть, видео нет). */
			fi.HDR = probed.HDR
			fi.Subtitles = probed.Subtitles
			srcReq.VProfile = probed.Profile
			srcReq.PixFmt = probed.PixFmt
			srcReq.VLevel = probed.Level
			srcReq.VCodecTag = probed.CodecTag
			srcReq.DVProfile = probed.DVProfile
			srcReq.DVBLSignalCompatID = probed.DVBLSignalCompatID
		}
	}
	src := store.MediaSource{
		Type: "torrent", TorrentHash: info.Hash, FileIndex: fi.ID,
		Container: extOf(fi.Path), VCodec: fi.VCodec, ACodec: fi.ACodec, BitrateKbps: fi.BitrateKbps,
		Width: fi.Width, Height: fi.Height, HDR: fi.HDR,
	}
	plan, err := r.PlanFile(ctx, src, float64(fi.DurationSec), srcReq)
	if err != nil {
		return plan, err
	}
	plan.FileID = fi.ID
	plan.FileSize = fi.Size
	if len(fi.Subtitles) > 0 {
		plan.Subtitles = append([]torrent.SubtitleStreamInfo(nil), fi.Subtitles...)
	}
	if fi.DurationSec > 0 {
		plan.Duration = float64(fi.DurationSec)
	}
	return plan, nil
}

// extOf возвращает расширение имени файла в нижнем регистре.
//
// Считается только по последнему элементу пути и только если это не скрытый
// файл без расширения: раньше `dir.d/file` давал «d/file», а `.hidden` —
// «hidden», и по такому «расширению» Resolver выбирал режим (ревью 2026-10-29, C35).
func extOf(path string) string {
	base := path
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	i := strings.LastIndex(base, ".")
	if i <= 0 || i == len(base)-1 {
		return ""
	}
	return strings.ToLower(base[i+1:])
}

func isVideoExt(ext string) bool {
	switch ext {
	case "mkv", "mp4", "m4v", "avi", "ts", "m2ts", "mts", "mov", "webm", "mpg", "mpeg", "flv", "wmv":
		return true
	}
	return false
}

// ---------- сессии ----------

// Session — активная сессия просмотра.
type Session struct {
	ID          string    `json:"session"`
	Mode        string    `json:"mode"`
	TVProfile   string    `json:"-"`
	SourceType  string    `json:"sourceType"`
	Hash        string    `json:"hash,omitempty"`
	FileID      int       `json:"fileId,omitempty"`
	MediaID     string    `json:"mediaItemId,omitempty"`
	SourceID    string    `json:"mediaSourceId,omitempty"`
	OnlineURL   string    `json:"onlineUrl,omitempty"`
	StartSec    float64   `json:"startPositionSec"`
	PositionSec float64   `json:"positionSec"`
	BufferedSec float64   `json:"bufferedSec"`
	Dropped     int       `json:"droppedFrames"`
	State       string    `json:"state"`
	Generation  int       `json:"generation"`
	CreatedAt   time.Time `json:"createdAt"`
	LastSeen    time.Time `json:"lastSeen"`
	StreamURL   string    `json:"stream"`
	AudioIdx    int       `json:"audioIdx"`
	SubsLang    string    `json:"subsLang,omitempty"`
	/* Ограничения транскода из Plan. Живут в сессии, потому что ffmpeg
	   запускается по сессии (HLS.Start → ffmpegArgs), а не по плану. */
	MaxHeight      int               `json:"-"`
	MaxBitrateKbps int               `json:"-"`
	HDRToSDR       bool              `json:"-"`
	SubTracks      []subtitles.Track `json:"-"`
}

func cloneSession(s Session) Session {
	if len(s.SubTracks) > 0 {
		tracks := make([]subtitles.Track, len(s.SubTracks))
		for i, tr := range s.SubTracks {
			if len(tr.InputHeaders) > 0 {
				tr.InputHeaders = append([]string(nil), tr.InputHeaders...)
			}
			tracks[i] = tr
		}
		s.SubTracks = tracks
	}
	return s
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

// ValidSessionID проверяет, что строка — идентификатор сессии, созданный Registry.New
// (префикс "s_", дальше строчные hex/цифры), и что её безопасно подставлять как
// ОДИН элемент пути.
//
// Зачем: {session} приходит из URL и попадает в filepath.Join(cacheDir, session),
// после чего HLS.Stop делает os.RemoveAll. ServeMux декодирует %2F в значении
// параметра, поэтому "../../data" превращалось в путь к каталогу данных orc
// (ревью 2026-10-29, находка о path traversal). Проверка формата, а не только
// запрет "..", закрывает и абсолютные пути, и пустые имена.
func ValidSessionID(id string) bool {
	if len(id) < 3 || len(id) > 64 || !strings.HasPrefix(id, "s_") {
		return false
	}
	for _, r := range id[2:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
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
	// В реестр и наружу уходит ОТДЕЛЬНАЯ копия: если отдать тот же указатель, что лежит
	// в карте, вызывающий начнёт менять поля вне блокировки (так handlePlay писал
	// StreamURL/State), а параллельный читатель получит гонку данных.
	stored := cloneSession(s)
	r.mu.Lock()
	r.sessions[s.ID] = &stored
	r.mu.Unlock()
	cp := cloneSession(s)
	return &cp
}

// Get возвращает СНИМОК сессии.
//
// Раньше отдавался указатель на живую запись: обработчики читали поля (PositionSec,
// Dropped, State) без блокировки, пока heartbeat/Update писали их под r.mu — это гонка
// данных (воспроизводится под -race: TestRegistryGetRace). Снимок разрывает связь:
// читатель видит согласованный набор полей, а менять состояние можно только через Update,
// который держит блокировку.
func (r *Registry) Get(id string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, false
	}
	cp := cloneSession(*s)
	return &cp, true
}

// Update применяет изменения к сессии (позиция/буфер/дропы/состояние) и возвращает
// СНИМОК результата.
//
// Возвращать саму запись нельзя: обработчик heartbeat/play получает её после снятия
// блокировки и читает поля, пока следующий /progress пишет их же — гонка данных
// (воспроизводится под -race: TestRegistryUpdateReturnsSnapshot).
func (r *Registry) Update(id string, fn func(*Session)) (*Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, false
	}
	fn(s)
	s.LastSeen = time.Now().UTC()
	cp := cloneSession(*s)
	return &cp, true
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
		out = append(out, cloneSession(*s))
	}
	return out
}

// ReapExpired закрывает сессии без heartbeat дольше ttl (30 с, docs/06 §6) и
// возвращает снимки закрытых сессий с их последними PositionSec и Dropped,
// чтобы вызывающий мог корректно финализировать записи в БД (#16).
func (r *Registry) ReapExpired(ttl time.Duration) []Session {
	cut := time.Now().UTC().Add(-ttl)
	var closed []Session
	r.mu.Lock()
	for id, s := range r.sessions {
		if s.LastSeen.Before(cut) {
			closed = append(closed, cloneSession(*s))
			delete(r.sessions, id)
		}
	}
	r.mu.Unlock()
	if len(closed) > 0 && r.lg != nil {
		r.lg.Info("сессии закрыты по таймауту heartbeat", "count", len(closed))
	}
	return closed
}

// Drain атомарно забирает и удаляет все оставшиеся активные сессии (используется
// при штатной остановке сервера, чтобы закрыть их записи в таблице playback).
func (r *Registry) Drain() []Session {
	r.mu.Lock()
	out := make([]Session, 0, len(r.sessions))
	for id, s := range r.sessions {
		out = append(out, cloneSession(*s))
		delete(r.sessions, id)
	}
	r.mu.Unlock()
	return out
}

// Reap закрывает сессии без heartbeat дольше ttl (30 с, docs/06 §6).
func (r *Registry) Reap(ttl time.Duration) []string {
	expired := r.ReapExpired(ttl)
	closed := make([]string, len(expired))
	for i := range expired {
		closed[i] = expired[i].ID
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
