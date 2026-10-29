package config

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

// DefaultTVProfile собирает профиль из конфига: значения из Sprint 0 подставляются сюда,
// пока тестов нет — используются согласованные «ожидаемые» значения (docs/04).
func DefaultTVProfile(cfg *Config) TVProfile {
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
			MaxBitrateMbps: TVProfileBudget(LinkMbpsDefault, cfg.Playback.LinkBudgetPercent),
		},
		Audio: TVProfileAudio{
			AAC: true, AC3: true, EAC3: true,
			// T-7: играет ли ТВ DTS — узнаем на живом железе; пока считаем «неизвестно»
			// и держим транскод в списке страховки.
			DTS:       "unknown",
			Transcode: []string{"dts", "truehd", "flac"},
		},
		HLS: TVProfileHLS{
			Preferred: "ts", SegmentSec: cfg.Playback.SegmentSec, KeyframeAligned: true,
		},
		Subtitles: TVProfileSubs{Mode: "overlay"},
		Network:   TVProfileNetwork{GatewayMode: "pc", DNSMode: "pc"},
	}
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

// VideoSupported сообщает, играет ли ТВ видеокодек в контейнере напрямую.
// HEVC на Tizen 3.0 идёт только в MKV/MP4/TS (docs/02, ADR-6).
func (p TVProfile) VideoSupported(vcodec, container string) bool {
	c := normalizeCodec(container)
	switch normalizeCodec(vcodec) {
	case "hevc", "h265":
		if !p.Video.HEVC {
			return false
		}
		return c == "mkv" || c == "mp4" || c == "ts"
	case "h264", "avc1", "avc":
		return p.Video.H264
	default:
		return false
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
