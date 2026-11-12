package config

import (
	"fmt"
	"strings"
)

// TVProfile — профиль телевизора (docs/08 §2, GET /api/v1/tv-profile).
// Создаётся по итогам Sprint 0 (docs/specs/hardware-verification.md) и правится в веб-морде
// без пересборки клиента. Профиль — единственный источник решений Playback Resolver'а.
type TVProfile struct {
	Model       string           `json:"model"`
	Tizen       string           `json:"tizen"`
	MaxLinkMbps int              `json:"maxLinkMbps"`
	Containers  []string         `json:"containers"`
	Video       TVProfileVideo   `json:"video"`
	Audio       TVProfileAudio   `json:"audio"`
	HLS         TVProfileHLS     `json:"hls"`
	Subtitles   TVProfileSubs    `json:"subtitles"`
	Network     TVProfileNetwork `json:"network"`
}

// TVProfileVideo — что ТВ умеет по видео.
type TVProfileVideo struct {
	H264 bool `json:"h264"`
	HEVC bool `json:"hevc"`
	// HDR10: true|false|"unknown" — до Sprint 0 значение unknown (docs/04, тест T-6).
	HDR10 string `json:"hdr10"`
	// MaxBitrateMbps — бюджет канала: maxLinkMbps × playback.linkBudgetPercent / 100.
	// Для UE49MU6100 (90 Мбит/с × 70 %) = 63. Менять вместе с конфигом сервера.
	MaxBitrateMbps int `json:"maxBitrateMbps"`
}

// TVProfileAudio — что ТВ умеет по звуку; transcode — кодеки, которые переводим в AAC.
type TVProfileAudio struct {
	AAC       bool     `json:"aac"`
	AC3       bool     `json:"ac3"`
	EAC3      bool     `json:"eac3"`
	DTS       string   `json:"dts"` // true|false|"unknown" — решается тестом T-7
	Transcode []string `json:"transcode"`
}

// TVProfileHLS — параметры HLS для этого ТВ.
type TVProfileHLS struct {
	Preferred       string `json:"preferred"` // ts|fmp4 (для Tizen 3.0 — ts)
	SegmentSec      int    `json:"segmentSec"`
	KeyframeAligned bool   `json:"keyframeAligned"`
}

// TVProfileSubs — способ показа субтитров (свой оверлей, docs/07 §8).
type TVProfileSubs struct {
	Mode string `json:"mode"` // overlay|external
}

// TVProfileNetwork — контур: шлюз и DNS указывают на ПК (docs/09 §3).
type TVProfileNetwork struct {
	GatewayMode string `json:"gatewayMode"` // pc|router
	DNSMode     string `json:"dnsMode"`     // pc|router
}

// LinkMbpsDefault — измеренная скорость канала ТВ (Sprint 0, тест T-2; docs/04).
// 100 Мбит/с — физический порт UE49MU6100, реальная пропускная ~90 Мбит/с.
const LinkMbpsDefault = 90

// TVProfileBudget считает бюджет битрейта: linkMbps × percent / 100.
func TVProfileBudget(linkMbps, percent int) int {
	if linkMbps <= 0 || percent <= 0 {
		return 0
	}
	return linkMbps * percent / 100
}

// Clone возвращает глубокую копию профиля ТВ (слайсы не разделяются с оригиналом).
func (p TVProfile) Clone() TVProfile {
	cp := p
	cp.Containers = cloneStrings(p.Containers)
	cp.Audio.Transcode = cloneStrings(p.Audio.Transcode)
	return cp
}

// DefaultTVProfile собирает профиль из конфига: значения из Sprint 0 подставляются сюда,
// пока тестов нет — используются согласованные «ожидаемые» значения (docs/04).
func DefaultTVProfile(cfg *Config) TVProfile {
	snap := cfg.Snapshot()
	if snap == nil {
		snap = Default()
	}
	return TVProfile{
		Model:       "Samsung UE49MU6100",
		Tizen:       "3.0",
		MaxLinkMbps: LinkMbpsDefault,
		Containers:  []string{"mkv", "mp4", "ts"},
		Video: TVProfileVideo{
			H264: true,
			HEVC: true,
			// До теста T-6 HDR10 не подтверждён — не обещаем его клиенту.
			HDR10:          "unknown",
			MaxBitrateMbps: TVProfileBudget(LinkMbpsDefault, snap.Playback.LinkBudgetPercent),
		},
		Audio: TVProfileAudio{
			AAC: true, AC3: true, EAC3: true,
			// T-7: играет ли ТВ DTS — узнаем на живом железе; пока считаем «неизвестно»
			// и держим транскод в списке страховки.
			DTS:       "unknown",
			Transcode: []string{"dts", "truehd", "flac"},
		},
		HLS: TVProfileHLS{
			Preferred: "ts", SegmentSec: snap.Playback.SegmentSec, KeyframeAligned: true,
		},
		Subtitles: TVProfileSubs{Mode: "overlay"},
		Network:   TVProfileNetwork{GatewayMode: "pc", DNSMode: "pc"},
	}
}

// ApplyTVOverrides накладывает оверрайды декодера из секции tv и бюджет канала поверх base.
func ApplyTVOverrides(base TVProfile, cfg *Config) TVProfile {
	p := base.Clone()
	snap := cfg.Snapshot()
	if snap == nil {
		return p
	}
	if snap.TV.DisableH264 {
		p.Video.H264 = false
	}
	if snap.TV.DisableHEVC {
		p.Video.HEVC = false
	}
	switch strings.ToLower(strings.TrimSpace(snap.TV.HDR10)) {
	case "supported", "true":
		p.Video.HDR10 = "true"
	case "unsupported", "false":
		p.Video.HDR10 = "false"
	case "unknown":
		p.Video.HDR10 = "unknown"
	}
	if snap.TV.MaxBitrateOverrideMbps > 0 {
		p.Video.MaxBitrateMbps = snap.TV.MaxBitrateOverrideMbps
	} else {
		p.Video.MaxBitrateMbps = TVProfileBudget(p.MaxLinkMbps, snap.Playback.LinkBudgetPercent)
	}
	return p
}

// BuildTVProfile собирает профиль ТВ из дефолтов модели и оверрайдов конфига (docs/06 §3, §5).
func BuildTVProfile(cfg *Config) TVProfile {
	return ApplyTVOverrides(DefaultTVProfile(cfg), cfg)
}

// VideoStreamInfo — расширенные параметры видеодорожки из ffprobe для проверки декодера ТВ.
// Пустые/нулевые поля означают «неизвестно» (обратная совместимость со сканом без ffprobe).
type VideoStreamInfo struct {
	Codec              string
	Profile            string
	PixFmt             string
	Level              int
	Width              int
	Height             int
	CodecTag           string
	DVProfile          int
	DVBLSignalCompatID int
}

// AudioSupported сообщает, играет ли ТВ кодек напрямую (или нужен транскод).
// Возвращает (поддержан, уверенность). Для DTS/T-7 уверенности нет до проверки на железе.
func (p TVProfile) AudioSupported(codec string) (bool, bool) {
	switch normalizeCodec(codec) {
	case "aac", "mp4a", "mp3":
		return p.Audio.AAC, true
	case "ac3":
		return p.Audio.AC3, true
	case "eac3", "ec3":
		return p.Audio.EAC3, true
	case "dts", "dca":
		if p.Audio.DTS == "true" {
			return true, true
		}
		if p.Audio.DTS == "false" {
			return false, true
		}
		return false, false // неизвестно: страхуемся транскодом
	default:
		return false, true
	}
}

// ContainerSupported сообщает, открывает ли ТВ этот контейнер вообще.
// Пустой список в профиле означает «ограничения нет»: старые конфиги без
// Containers не должны внезапно начинать ремуксить всё подряд.
func (p TVProfile) ContainerSupported(container string) bool {
	if len(p.Containers) == 0 {
		return true
	}
	c := normalizeCodec(container)
	if c == "" {
		return true
	}
	for _, allowed := range p.Containers {
		if normalizeCodec(allowed) == c {
			return true
		}
	}
	return false
}

// VideoSupported сообщает, играет ли ТВ видеокодек в контейнере напрямую.
// HEVC на Tizen 3.0 идёт только в MKV/MP4/TS (docs/02, ADR-6).
//
// Контейнер проверяется для ЛЮБОГО кодека: раньше H.264 в .avi/.mpg считался
// поддержанным (проверялся только кодек), /play отдавал direct, и ТВ пытался
// открыть файл, который не открывает (ревью 2026-10-29, C14).
func (p TVProfile) VideoSupported(vcodec, container string) bool {
	if !p.ContainerSupported(container) {
		return false
	}
	if !p.VideoCodecSupported(vcodec) {
		return false
	}
	c := normalizeCodec(container)
	if isHEVC(vcodec) {
		// HEVC в контейнерах помимо MKV/MP4/TS ТВ не открывает (docs/02, ADR-6):
		// лечится ремуксом, поэтому проверка контейнера живёт здесь, а не в
		// VideoCodecSupported (иначе H.264 в том же AVI считался бы неподдержанным
		// кодеком и уезжал в транскод вместо перепаковки).
		return c == "mkv" || c == "mp4" || c == "ts"
	}
	return true
}

// VideoCodecSupported — понимает ли ТВ кодек ВНЕ ЗАВИСИМОСТИ от контейнера.
// Нужен резолверу, чтобы отличить «не тот контейнер» (ремукс) от «не тот
// кодек» (транскод).
func (p TVProfile) VideoCodecSupported(vcodec string) bool {
	switch normalizeCodec(vcodec) {
	case "hevc", "h265", "hev1", "hvc1":
		return p.Video.HEVC
	case "h264", "avc1", "avc":
		return p.Video.H264
	default:
		return false
	}
}

// CheckVideoStream проверяет аппаратные ограничения декодера UE49MU6100 (Tizen 3.0)
// по кодеку, профилю, глубине цвета, субдискретизации, уровню, разрешению и Dolby Vision.
// Пустые profile/pix_fmt/level не бракуют поток (обратная совместимость).
func (p TVProfile) CheckVideoStream(v VideoStreamInfo) (bool, string) {
	codec := normalizeCodec(v.Codec)
	if codec == "" {
		return true, ""
	}
	if !p.VideoCodecSupported(v.Codec) {
		return false, "видео " + v.Codec + " не поддержано профилем ТВ — транскод в H.264"
	}
	prof := strings.ToLower(strings.TrimSpace(v.Profile))
	pix := strings.ToLower(strings.TrimSpace(v.PixFmt))
	tag := strings.ToLower(strings.TrimSpace(v.CodecTag))

	if isH264(v.Codec) {
		if strings.Contains(prof, "high 10") || strings.Contains(prof, "hi10") || strings.Contains(prof, "high 12") ||
			strings.Contains(pix, "10le") || strings.Contains(pix, "10be") ||
			strings.Contains(pix, "12le") || strings.Contains(pix, "12be") ||
			strings.Contains(pix, "p10") || strings.Contains(pix, "p12") {
			return false, fmt.Sprintf("H.264 10/12-bit (%s) не декодируется аппаратно на Tizen 3.0 — транскод в 8-bit H.264",
				describeVideoStream(v.Profile, v.PixFmt))
		}
		if hasNon420Chroma(prof, pix) {
			return false, fmt.Sprintf("субдискретизация H.264 (%s) не поддержана (нужен 4:2:0) — транскод в H.264",
				describeVideoStream(v.Profile, v.PixFmt))
		}
		if v.Level > 51 {
			return false, fmt.Sprintf("уровень H.264 Level %s выше потолка 5.1 — транскод в H.264",
				formatVideoLevel(v.Level, false))
		}
		if v.Width > 3840 || v.Height > 2160 {
			return false, fmt.Sprintf("разрешение H.264 %dx%d выше потолка 3840x2160 — транскод в H.264",
				v.Width, v.Height)
		}
		return true, ""
	}

	if isHEVC(v.Codec) {
		// Dolby Vision без базового слоя HDR10/SDR: Profile 5 (IPTPQc2),
		// любой DV с dv_bl_signal_compatibility_id == 0, либо dvh1/dvhe без совместимого BL.
		hasCompatBL := (v.DVProfile == 7 || v.DVProfile == 8) &&
			(v.DVBLSignalCompatID == 1 || v.DVBLSignalCompatID == 2 || v.DVBLSignalCompatID == 4)
		if v.DVProfile == 5 || (v.DVProfile > 0 && v.DVBLSignalCompatID == 0) ||
			((tag == "dvh1" || tag == "dvhe") && !hasCompatBL) {
			return false, fmt.Sprintf("Dolby Vision без базового слоя HDR10/SDR (профиль %d, тег %s) не декодируется на Tizen 3.0 — транскод в H.264",
				v.DVProfile, v.CodecTag)
		}
		if strings.Contains(prof, "main 12") || strings.Contains(pix, "12le") ||
			strings.Contains(pix, "12be") || strings.Contains(pix, "p12") {
			return false, fmt.Sprintf("HEVC 12-bit (%s) не декодируется аппаратно на Tizen 3.0 — транскод в H.264",
				describeVideoStream(v.Profile, v.PixFmt))
		}
		if hasNon420Chroma(prof, pix) {
			return false, fmt.Sprintf("субдискретизация HEVC (%s) не поддержана (нужен 4:2:0) — транскод в H.264",
				describeVideoStream(v.Profile, v.PixFmt))
		}
		if hevcLevelUnsupported(v.Level) {
			return false, fmt.Sprintf("уровень HEVC Level %s выше потолка 5.1 — транскод в H.264",
				formatVideoLevel(v.Level, true))
		}
		if v.Width > 3840 || v.Height > 2160 {
			return false, fmt.Sprintf("разрешение HEVC %dx%d выше потолка 3840x2160 — транскод в H.264",
				v.Width, v.Height)
		}
	}
	return true, ""
}

func isH264(vcodec string) bool {
	c := normalizeCodec(vcodec)
	return c == "h264" || c == "avc1" || c == "avc"
}

func isHEVC(vcodec string) bool {
	c := normalizeCodec(vcodec)
	return c == "hevc" || c == "h265" || c == "hev1" || c == "hvc1"
}

func hasNon420Chroma(prof, pix string) bool {
	return strings.Contains(pix, "422") || strings.Contains(pix, "444") ||
		strings.Contains(prof, "4:2:2") || strings.Contains(prof, "4:4:4") ||
		strings.Contains(prof, "high 422") || strings.Contains(prof, "high 444")
}

// hevcLevelUnsupported учитывает оба представления уровня HEVC:
// в ffprobe general_level_idc кодируется как level*30 (L5.0=150, L5.1=153, L5.2=156),
// а в сокращённой записи — как level*10 (L5.1=51, L5.2=52).
func hevcLevelUnsupported(level int) bool {
	if level <= 0 {
		return false
	}
	if level >= 90 {
		return level > 153
	}
	return level > 51
}

func formatVideoLevel(level int, hevc bool) string {
	if hevc && level >= 90 {
		major := level / 30
		minor := (level % 30) / 3
		return fmt.Sprintf("%d.%d", major, minor)
	}
	if level >= 10 {
		return fmt.Sprintf("%d.%d", level/10, level%10)
	}
	return fmt.Sprintf("%d", level)
}

func describeVideoStream(profile, pixFmt string) string {
	p := strings.TrimSpace(profile)
	px := strings.TrimSpace(pixFmt)
	switch {
	case p != "" && px != "":
		return p + "/" + px
	case p != "":
		return p
	case px != "":
		return px
	default:
		return "unknown"
	}
}

func normalizeCodec(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		// Разделители не значимы: «h.264», «H 264» и «h264» — один кодек. Без
		// этого файл с «h.264» из чужого ffprobe признаётся неподдерживаемым,
		// хотя ТВ его играет.
		if r == '-' || r == ' ' || r == '.' {
			continue
		}
		out = append(out, r)
	}
	return string(out)
}
