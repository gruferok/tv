// Package config — загрузка, валидация и сохранение config/orc.config.json (docs/06 §3).
//
// Правила:
//   - отсутствующие обязательные поля — ошибка старта с понятным текстом;
//   - неизвестные поля — предупреждение (возвращаются из Load), не ошибка;
//   - относительные пути в конфиге считаются от каталога конфига (базовый каталог orc),
//     чтобы C:\tv\bin\orc.exe работал при любом рабочем каталоге службы.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Config — корень orc.config.json.
type Config struct {
	Version    int        `json:"version"`
	Auth       Auth       `json:"auth"`
	HTTP       HTTP       `json:"http"`
	DNS        DNS        `json:"dns"`
	Core       Core       `json:"core"`
	Delivery   Delivery   `json:"delivery"`
	TorrServer TorrServer `json:"torrserver"`
	FFmpeg     FFmpeg     `json:"ffmpeg"`
	Files      Files      `json:"files"`
	Catalog    Catalog    `json:"catalog"`
	Search     Search     `json:"search"`
	Playback   Playback   `json:"playback"`
	Jobs       Jobs       `json:"jobs"`
	Log        LogCfg     `json:"log"`
	Browser    Browser    `json:"browser"` // фоновый Chrome: доставка онлайн-контента (docs/12 §4)
	TV         TV         `json:"tv"`      // ТВ как устройство: WS-remote, WOL (docs/12 §5.6)
	TVLink     TVLink     `json:"tvlink"`  // канал «панель ↔ приложение» (docs/12 §5, ADR-14)

	// Path — путь, из которого конфиг был загружен (не сериализуется).
	Path string `json:"-"`
}

// Auth — авторизация ТВ и веб-морды.
type Auth struct {
	Token        string `json:"token"`
	AllowLanOnly bool   `json:"allowLanOnly"`
	Disabled     bool   `json:"disabled"`
}

// HTTP — порты и адрес прослушивания (docs/08 §0).
type HTTP struct {
	APIPort   int    `json:"apiPort"`   // 8000 — API + веб-морда
	HLSPort   int    `json:"hlsPort"`   // 8001 — HLS + субтитры
	FilesPort int    `json:"filesPort"` // 8002 — раздача файлов (Range)
	Bind      string `json:"bind"`      // 0.0.0.0 — слушать на всех интерфейсах (ТВ ходит по LAN)
}

// DNS — встроенный DNS-сервис для ТВ (docs/06 §9, docs/09 §4).
type DNS struct {
	Enabled    bool     `json:"enabled"`
	Listen     string   `json:"listen"`     // 0.0.0.0:53
	AllowCIDR  []string `json:"allowCidr"`  // кому отвечаем: только своя LAN
	Upstreams  []string `json:"upstreams"`  // куда пересылаем (роутер, публичные)
	Blocklist  []string `json:"blocklist"`  // тематические списки: ads, telemetry
	CacheSec   int      `json:"cacheSec"`   // TTL кэша ответов
	PolicyMode string   `json:"policyMode"` // vpn|direct — как решать домены без явного правила
}

// Core — управляемое ядро маршрутизации (sing-box; docs/06 §8, docs/09 §5).
type Core struct {
	Kind        string     `json:"kind"`       // singbox
	Binary      string     `json:"binary"`     // bin/sing-box.exe
	ConfigPath  string     `json:"configPath"` // config/core.generated.json — генерирует orc
	RulesPath   string     `json:"rulesPath"`  // config/rules.json — редактируется из приложения
	ProfilesDir string     `json:"profilesDir"`
	AutoStart   bool       `json:"autoStart"`
	KillSwitch  KillSwitch `json:"killSwitch"`
}

// KillSwitch — поведение при падении ядра (docs/05 §6).
type KillSwitch struct {
	Enabled bool   `json:"enabled"`
	Action  string `json:"action"` // stop-services | block-all (НЕ disable-forwarding: параметры маршрутизации Windows не трогаем, см. docs/13)
}

// Delivery — режим доставки интернет-трафика для ТВ без форвардинга Windows (docs/13 §6).
type Delivery struct {
	Mode      string `json:"mode"`      // direct | pc-proxy
	ProxyAddr string `json:"proxyAddr"` // справочный host:port прокси на ПК (например <IP-ПК>:2080)
}

// TorrServer — внешний торрент-мотор (docs/06 §7).
type TorrServer struct {
	Binary         string `json:"binary"`
	Addr           string `json:"addr"` // 127.0.0.1:8090 — только loopback
	User           string `json:"user"`
	Pass           string `json:"pass"`
	CacheSizeMb    int    `json:"cacheSizeMb"`
	DiskCacheMb    int    `json:"diskCacheMb"`
	PreloadPercent int    `json:"preloadPercent"`
	DisableUpload  bool   `json:"disableUpload"` // раздача по умолчанию выключена (docs/06 §7)
}

// FFmpeg — параметры транскодирования.
type FFmpeg struct {
	Path          string `json:"path"`
	HWAccel       string `json:"hwaccel"`     // auto|none|qsv|nvenc
	H264Encoder   string `json:"h264Encoder"` // auto|libx264|h264_qsv|h264_nvenc
	MaxConcurrent int    `json:"maxConcurrent"`
}

// Files — корни «полки файлов» на ПК.
type Files struct {
	Roots        []string `json:"roots"`
	ExcludeGlobs []string `json:"excludeGlobs"`
	Extensions   []string `json:"extensions"`
}

// Catalog — метаданные провайдера каталога (по умолчанию TMDB).
type Catalog struct {
	Provider    string `json:"provider"`
	BaseURL     string `json:"baseUrl"`
	TMDBKey     string `json:"tmdbKey"`
	Language    string `json:"language"`
	PosterWidth int    `json:"posterWidth"`
	CacheDir    string `json:"cacheDir"`
}

// Search — внешние индексаторы (torznab).
type Search struct {
	Torznab []TorznabIndexer `json:"torznab"`
}

// TorznabIndexer — один Jackett/Prowlarr-индексер.
type TorznabIndexer struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	APIKey string `json:"apiKey"`
}

// Playback — бюджет битрейта и тайминги (docs/06 §5).
type Playback struct {
	// Линк-бюджет: maxLinkMbps × linkBudgetPercent / 100 = 90 × 70 % = 63 Мбит/с.
	// Ровно это значение обязано стоять в tv-profile.maxBitrateMbps — менять оба поля только вместе.
	LinkBudgetPercent int `json:"linkBudgetPercent"`
	SegmentSec        int `json:"segmentSec"`
	PlayTimeoutSec    int `json:"playTimeoutSec"`
	HLSCacheSegments  int `json:"hlsCacheSegments"`
}

// Jobs — фоновые задачи.
type Jobs struct {
	ScanCron         string `json:"scanCron"`
	PosterPrefetch   bool   `json:"posterPrefetch"`
	CacheCleanupDays int    `json:"cacheCleanupDays"`
}

// LogCfg — логирование.
type LogCfg struct {
	Level          string `json:"level"`
	Dir            string `json:"dir"`
	KeepDays       int    `json:"keepDays"`
	ConnectionsLog bool   `json:"connectionsLog"`
}

// Browser — фоновый браузер на ПК: доставка онлайн-потоков в фоне (docs/12 §4, ADR-17).
//
// Окно живёт за пределами экранов (offscreen) или в headless-режиме, звук страницы заглушен:
// на ТВ идёт звук извлечённого потока, а не с ПК. CDP слушается только на 127.0.0.1 (ADR-16).
type Browser struct {
	Binary          string   `json:"binary"`          // путь к chrome.exe; пусто — автопоиск
	LaunchMode      string   `json:"launchMode"`      // user-session | headless
	ProfileDir      string   `json:"profileDir"`      // куки/логины сайтов
	RemoteDebugPort int      `json:"remoteDebugPort"` // 1024..65535 (по умолчанию 9222) — только 127.0.0.1
	ExtensionsDir   string   `json:"extensionsDir"`   // распакованные расширения (MV3)
	Offscreen       bool     `json:"offscreen"`       // держать окно за пределами экранов
	WindowX         int      `json:"windowX"`
	WindowY         int      `json:"windowY"`
	WindowW         int      `json:"windowW"`
	WindowH         int      `json:"windowH"`
	MuteAudio       bool     `json:"muteAudio"` // звук страницы не нужен: звук идёт с потока
	HWAccel         bool     `json:"hardwareAcceleration"`
	SniffPatterns   []string `json:"sniffPatterns"`   // маски URL, по которым ищем поток
	SniffTimeoutSec int      `json:"sniffTimeoutSec"` // таймаут ожидания потока (по умолчанию 20 с)
	RecipesPath     string   `json:"recipesPath"`     // config/browser.recipes.json
	MaxTabs         int      `json:"maxTabs"`         // сколько вкладок держим одновременно (1..8)
	IdleStopSec     int      `json:"idleStopSec"`     // гасим браузер после простоя (30..86400 с)
}

// TV — телевизор как управляемое устройство (docs/12 §5.6).
//
// WS-remote Samsung: ws://<ТВ>:8001 (2016+) либо wss://<ТВ>:8002 с токеном (2018+).
// Для 2017 M-серии пробуем оба порта (T-25). Pairing одноразовый: «Разрешить» на ТВ.
type TV struct {
	IP                     string `json:"ip"`                               // 192.168.1.60
	Port                   int    `json:"port"`                             // 8001 | 8002 — из порта выводится схема: 8002 → wss
	Token                  string `json:"token"`                            // токен паринга WS-remote
	MAC                    string `json:"mac"`                              // для Wake-on-LAN (кнопка «Разбудить» в панели)
	AppID                  string `json:"appId"`                            // наше приложение: OrcTv00.App
	BrowserAppID           string `json:"browserAppId"`                     // штатный браузер ТВ: org.tizen.browser
	KeyDelayMs             int    `json:"keyDelayMs"`                       // пауза между ключами (ТВ не любит очередь)
	HDR10                  string `json:"hdr10,omitempty"`                  // оверрайд HDR10: supported | unsupported | unknown
	DisableHEVC            bool   `json:"disableHevc,omitempty"`            // принудительно отключить аппаратный HEVC
	DisableH264            bool   `json:"disableH264,omitempty"`            // принудительно отключить аппаратный H.264
	MaxBitrateOverrideMbps int    `json:"maxBitrateOverrideMbps,omitempty"` // явный оверрайд потолка битрейта Мбит/с (0 — из linkBudgetPercent)
}

// TVLink — транспорт «панель ↔ приложение» (docs/12 §5.4, ADR-14).
type TVLink struct {
	LongPollSec   int `json:"longPollSec"`   // сколько приложение висит в long-poll
	StateHz       int `json:"stateHz"`       // частота отправки состояния приложением
	CommandTtlSec int `json:"commandTtlSec"` // сколько команда живёт в очереди
}

// Default возвращает конфиг со значениями по умолчанию (без токена — его добавит EnsureToken).
func Default() *Config {
	return &Config{
		Version: 1,
		Auth:    Auth{AllowLanOnly: true},
		HTTP:    HTTP{APIPort: 8000, HLSPort: 8001, FilesPort: 8002, Bind: "0.0.0.0"},
		DNS: DNS{
			Enabled:   false,
			Listen:    "0.0.0.0:53",
			AllowCIDR: []string{"192.168.1.0/24"},
			Upstreams: []string{"192.168.1.1", "1.1.1.1"},
			Blocklist: []string{"ads", "telemetry"},
			CacheSec:  600,
		},
		Core: Core{
			Kind: "singbox", Binary: "bin/sing-box.exe",
			ConfigPath: "config/core.generated.json", RulesPath: "config/rules.json",
			ProfilesDir: "config/vpn-profiles", AutoStart: true,
			KillSwitch: KillSwitch{Enabled: true, Action: "stop-services"},
		},
		Delivery: Delivery{
			Mode:      "direct",
			ProxyAddr: "",
		},
		TorrServer: TorrServer{
			Binary: "bin/torrserver.exe", Addr: "127.0.0.1:8090",
			CacheSizeMb: 512, DiskCacheMb: 4096, PreloadPercent: 5, DisableUpload: true,
		},
		FFmpeg: FFmpeg{Path: "bin/ffmpeg.exe", HWAccel: "auto", H264Encoder: "auto", MaxConcurrent: 2},
		Files: Files{
			Roots:      []string{},
			Extensions: []string{".mkv", ".mp4", ".avi", ".ts", ".m4v", ".mov"},
		},
		Catalog: Catalog{
			Provider: "tmdb", BaseURL: "https://api.themoviedb.org/3",
			Language: "ru-RU", PosterWidth: 1280, CacheDir: "data/posters",
		},
		Playback: Playback{LinkBudgetPercent: 70, SegmentSec: 4, PlayTimeoutSec: 20, HLSCacheSegments: 12},
		Jobs:     Jobs{ScanCron: "0 4 * * *", PosterPrefetch: true, CacheCleanupDays: 14},
		Log:      LogCfg{Level: "info", Dir: "logs", KeepDays: 14, ConnectionsLog: true},
		Browser: Browser{
			Binary: "", LaunchMode: "user-session", ProfileDir: "data/browser",
			RemoteDebugPort: 9222, ExtensionsDir: "config/extensions",
			Offscreen: true, WindowX: -3000, WindowY: 0, WindowW: 1920, WindowH: 1080,
			MuteAudio: true, HWAccel: true,
			SniffPatterns:   []string{`\.m3u8`, `\.mpd`, `\.ism/Manifest`, `\.ts(\?|$)`, `\.mp4(\?|$)`},
			SniffTimeoutSec: 20,
			RecipesPath:     "config/browser.recipes.json", MaxTabs: 2, IdleStopSec: 900,
		},
		TV: TV{
			Port: 8001, AppID: "Jellyfin01.App", BrowserAppID: "org.tizen.browser", KeyDelayMs: 120,
		},
		TVLink: TVLink{LongPollSec: 30, StateHz: 1, CommandTtlSec: 300},
	}
}

// Load читает конфиг, накладывает дефолты, генерирует токен при первом старте.
// Второе возвращаемое значение — предупреждения (неизвестные поля, пустые необязательные значения).
func Load(path string) (*Config, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("не удалось прочитать конфиг %s: %w", path, err)
	}
	cfg := Default()
	cfg.Path = path
	// Строгий разбор по известным полям: неизвестные выявляем сравнением ключей.
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, nil, fmt.Errorf("конфиг %s содержит ошибку JSON: %w", path, err)
	}
	unknown := unknownKeys(raw, cfg)
	if err := cfg.Validate(); err != nil {
		return nil, unknown, err
	}
	return cfg, unknown, nil
}

// Validate проверяет обязательные поля и внутреннюю согласованность.
func (c *Config) Validate() error {
	var errs []string
	if c.Version <= 0 {
		errs = append(errs, "version: обязательное поле (ожидается 1)")
	}
	if c.HTTP.APIPort < 1 || c.HTTP.APIPort > 65535 {
		errs = append(errs, "http.apiPort: должен быть в диапазоне 1..65535")
	}
	if c.HTTP.HLSPort < 1 || c.HTTP.HLSPort > 65535 {
		errs = append(errs, "http.hlsPort: должен быть в диапазоне 1..65535")
	}
	if c.HTTP.FilesPort < 1 || c.HTTP.FilesPort > 65535 {
		errs = append(errs, "http.filesPort: должен быть в диапазоне 1..65535")
	}
	if c.HTTP.HLSPort == c.HTTP.APIPort || c.HTTP.FilesPort == c.HTTP.APIPort || c.HTTP.FilesPort == c.HTTP.HLSPort {
		errs = append(errs, "http: порты apiPort/hlsPort/filesPort должны различаться (8000/8001/8002)")
	}
	if c.DNS.Enabled {
		if _, _, err := net.SplitHostPort(c.DNS.Listen); err != nil {
			errs = append(errs, "dns.listen: ожидается host:port (например 0.0.0.0:53)")
		}
		if len(c.DNS.AllowCIDR) == 0 {
			errs = append(errs, "dns.allowCidr: пустой список — DNS отвечал бы всей сети; укажите свою LAN")
		}
		for _, cidr := range c.DNS.AllowCIDR {
			if _, _, err := net.ParseCIDR(strings.TrimSpace(cidr)); err != nil {
				errs = append(errs, fmt.Sprintf("dns.allowCidr: %q не является CIDR", cidr))
			}
		}
	}
	if c.Core.Kind == "" {
		errs = append(errs, "core.kind: не задан тип ядра")
	}
	if strings.TrimSpace(c.Core.KillSwitch.Action) == "" {
		c.Core.KillSwitch.Action = "stop-services"
	}
	switch c.Core.KillSwitch.Action {
	case "stop-services", "block-all":
	case "disable-forwarding":
		errs = append(errs, "core.killSwitch.action: значение disable-forwarding запрещено политикой проекта (docs/09, docs/13); укажите stop-services или block-all")
	default:
		errs = append(errs, "core.killSwitch.action: ожидается stop-services или block-all")
	}
	if strings.TrimSpace(c.Delivery.Mode) == "" {
		c.Delivery.Mode = "direct"
	}
	switch c.Delivery.Mode {
	case "direct", "pc-proxy":
	default:
		errs = append(errs, "delivery.mode: ожидается direct или pc-proxy")
	}
	if pa := strings.TrimSpace(c.Delivery.ProxyAddr); pa != "" {
		host, portStr, err := net.SplitHostPort(pa)
		port, perr := strconv.Atoi(portStr)
		if err != nil || strings.TrimSpace(host) == "" || perr != nil || port < 1 || port > 65535 {
			errs = append(errs, "delivery.proxyAddr: ожидается host:port (например <IP-ПК>:2080)")
		} else {
			c.Delivery.ProxyAddr = pa
		}
	}
	if c.Playback.LinkBudgetPercent <= 0 || c.Playback.LinkBudgetPercent > 100 {
		errs = append(errs, "playback.linkBudgetPercent: должен быть 1..100")
	}
	if c.Playback.SegmentSec != 4 {
		// 4 с — значение, под которое настроены keyframe-выравнивание и preload (docs/06 §6).
		errs = append(errs, "playback.segmentSec: поддерживается только 4 (значение согласовано с HLS-прокси)")
	}
	if c.FFmpeg.MaxConcurrent <= 0 {
		errs = append(errs, "ffmpeg.maxConcurrent: должен быть больше нуля")
	}
	switch c.Browser.LaunchMode {
	case "user-session", "headless":
	default:
		errs = append(errs, "browser.launchMode: ожидается user-session или headless")
	}
	if c.Browser.RemoteDebugPort < 1024 || c.Browser.RemoteDebugPort > 65535 {
		errs = append(errs, "browser.remoteDebugPort: должен быть в диапазоне 1024..65535 (биндится только на 127.0.0.1)")
	} else if c.Browser.RemoteDebugPort == c.HTTP.APIPort || c.Browser.RemoteDebugPort == c.HTTP.HLSPort || c.Browser.RemoteDebugPort == c.HTTP.FilesPort {
		errs = append(errs, "browser.remoteDebugPort: не должен совпадать с портами http")
	}
	if strings.TrimSpace(c.Browser.ProfileDir) == "" {
		errs = append(errs, "browser.profileDir: не задан каталог профиля")
	}
	if strings.TrimSpace(c.Browser.ExtensionsDir) == "" {
		errs = append(errs, "browser.extensionsDir: не задан каталог расширений")
	}
	if c.Browser.WindowW <= 0 || c.Browser.WindowH <= 0 {
		errs = append(errs, "browser.windowW/windowH: размеры окна должны быть больше нуля")
	}
	if len(c.Browser.SniffPatterns) == 0 {
		errs = append(errs, "browser.sniffPatterns: список масок не может быть пустым")
	} else {
		for _, pat := range c.Browser.SniffPatterns {
			if strings.TrimSpace(pat) == "" {
				errs = append(errs, "browser.sniffPatterns: пустая маска недопустима")
				continue
			}
			if _, err := regexp.Compile(pat); err != nil {
				errs = append(errs, fmt.Sprintf("browser.sniffPatterns: некорректное выражение %q: %v", pat, err))
			}
		}
	}
	if c.Browser.SniffTimeoutSec == 0 {
		c.Browser.SniffTimeoutSec = 20
	}
	if c.Browser.SniffTimeoutSec < 1 || c.Browser.SniffTimeoutSec > 120 {
		errs = append(errs, "browser.sniffTimeoutSec: ожидается 1..120")
	}
	if c.Browser.MaxTabs < 1 || c.Browser.MaxTabs > 8 {
		errs = append(errs, "browser.maxTabs: ожидается 1..8")
	}
	if c.Browser.IdleStopSec < 30 || c.Browser.IdleStopSec > 86400 {
		errs = append(errs, "browser.idleStopSec: ожидается 30..86400")
	}
	if c.TV.IP != "" && c.TV.Port != 8001 && c.TV.Port != 8002 {
		errs = append(errs, "tv.port: WS-remote Samsung отвечает на 8001 (ws) или 8002 (wss)")
	}
	switch strings.ToLower(strings.TrimSpace(c.TV.HDR10)) {
	case "", "unknown", "supported", "unsupported", "true", "false":
	default:
		errs = append(errs, "tv.hdr10: ожидается supported, unsupported или unknown")
	}
	if c.TV.MaxBitrateOverrideMbps < 0 {
		errs = append(errs, "tv.maxBitrateOverrideMbps: не может быть отрицательным")
	}
	if c.TVLink.LongPollSec < 5 || c.TVLink.LongPollSec > 60 {
		errs = append(errs, "tvlink.longPollSec: ожидается 5..60 (дольше — таймауты прокси)")
	}
	if c.TVLink.StateHz < 1 || c.TVLink.StateHz > 10 {
		errs = append(errs, "tvlink.stateHz: ожидается 1..10")
	}
	if c.TVLink.CommandTtlSec < 30 {
		errs = append(errs, "tvlink.commandTtlSec: минимум 30 (команда должна успеть дойти)")
	}
	if len(errs) > 0 {
		return errors.New("конфиг невалиден: " + strings.Join(errs, "; "))
	}
	return nil
}

// unknownKeys ищет в исходном JSON ключи, которых нет в структуре конфига.
func unknownKeys(raw []byte, cfg *Config) []string {
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		return nil
	}
	known := topLevelKeys(cfg)
	var out []string
	for k := range got {
		if !known[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func topLevelKeys(cfg *Config) map[string]bool {
	known := map[string]bool{}
	b, err := json.Marshal(cfg)
	if err != nil {
		return known
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return known
	}
	for k := range m {
		known[k] = true
	}
	return known
}

// saveMu сериализует транзакцию «изменить поля → проверить → записать на диск».
//
// Писателей несколько: веб-морда (смена настроек, ротация токена) и фоновый
// колбэк токена паринга ТВ в cmd/orc.
//
// cfgMu защищает чтение и публикацию всех полей *Config в памяти (включая Auth,
// TV, Files, Playback, Log и Path). Строгий порядок блокировок везде:
// сначала saveMu, затем cfgMu (никогда наоборот).
var (
	saveMu sync.Mutex
	cfgMu  sync.RWMutex
)

func cloneStrings(src []string) []string {
	if src == nil {
		return nil
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

func cloneTorznab(src []TorznabIndexer) []TorznabIndexer {
	if src == nil {
		return nil
	}
	out := make([]TorznabIndexer, len(src))
	copy(out, src)
	return out
}

// cloneUnlocked возвращает глубокую копию структуры Config без взятия локов
// (вызывающий сам держит cfgMu при чтении живого конфига).
func cloneUnlocked(src *Config) Config {
	cp := *src
	cp.DNS.AllowCIDR = cloneStrings(src.DNS.AllowCIDR)
	cp.DNS.Upstreams = cloneStrings(src.DNS.Upstreams)
	cp.DNS.Blocklist = cloneStrings(src.DNS.Blocklist)
	cp.Files.Roots = cloneStrings(src.Files.Roots)
	cp.Files.ExcludeGlobs = cloneStrings(src.Files.ExcludeGlobs)
	cp.Files.Extensions = cloneStrings(src.Files.Extensions)
	cp.Search.Torznab = cloneTorznab(src.Search.Torznab)
	cp.Browser.SniffPatterns = cloneStrings(src.Browser.SniffPatterns)
	return cp
}

// Save записывает конфиг на диск (атомарно: временный файл + переименование).
func (c *Config) Save(path string) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return c.saveLocked(path)
}

func (c *Config) saveLocked(path string) error {
	if c == nil {
		return errors.New("конфиг не инициализирован")
	}
	// Снимаем глубокую копию под коротким RLock и сразу отпускаем лок:
	// дисковый I/O не блокирует конкурентных читателей.
	cfgMu.RLock()
	snap := cloneUnlocked(c)
	cfgMu.RUnlock()

	if path == "" {
		path = snap.Path
	}
	if path == "" {
		return errors.New("не задан путь конфига")
	}
	// Проверка до любых операций с файлами: раньше запись делалась «временный
	// файл + rename», и при ошибке на rename в каталоге оставался os.WriteFile-
	// мусор (.tmp). Теперь сначала убеждаемся, что каталог цели доступен для
	// записи (на Windows проверка пишется в сам файл — там delete/replace
	// разрешён даже в read-only каталоге), и только потом пишем. (C11)
	if err := checkDirWritable(filepath.Dir(path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(&snap, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// checkDirWritable убеждается, что в каталог dir можно писать, до того как
// сохранение оставит после себя временный файл. Реализация: создаём в dir
// служебный .probe-файл и удаляем его. На Windows rename поверх существующего
// файла разрешён даже когда каталог защищён от изменения, поэтому проверка
// каталога — единственный способ заранее узнать, что атомарная запись
// завершится успехом целиком (ревью 2026-11-12, C11).
func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".orc-save-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// Snapshot потокобезопасно возвращает глубокую копию конфига: ни один слайс не
// разделяется с живым экземпляром.
func (c *Config) Snapshot() *Config {
	if c == nil {
		return nil
	}
	cfgMu.RLock()
	cp := cloneUnlocked(c)
	cfgMu.RUnlock()
	return &cp
}

// ApplyLocked публикует подготовленную копию next в живой конфиг под cfgMu.Lock().
// Вызывать внутри транзакции Begin/End после успешных Validate() и SaveLocked().
func (c *Config) ApplyLocked(next *Config) {
	if c == nil || next == nil {
		return
	}
	cp := cloneUnlocked(next)
	cfgMu.Lock()
	*c = cp
	cfgMu.Unlock()
}

// Begin/End + SaveLocked — взять блокировку конфига на время «изменить поля →
// записать». Нужно, чтобы изменение и запись были одним неделимым шагом
// относительно других писателей: Save сам блокировку берёт, поэтому внутри
// Begin/End зовём SaveLocked.
func (c *Config) Begin() { saveMu.Lock() }

func (c *Config) End() { saveMu.Unlock() }

// SaveLocked — запись под уже взятой блокировкой (Begin/End).
func (c *Config) SaveLocked(path string) error { return c.saveLocked(path) }

// Token возвращает действующий токен (пустая строка — токена нет).
func (c *Config) Token() string {
	if c == nil {
		return ""
	}
	cfgMu.RLock()
	v := c.Auth.Token
	cfgMu.RUnlock()
	return v
}

// SetToken публикует новый токен. Вызывать под Begin/End, если вместе с токеном
// меняются другие поля конфига.
func (c *Config) SetToken(token string) {
	if c == nil {
		return
	}
	cfgMu.Lock()
	c.Auth.Token = token
	cfgMu.Unlock()
}

// AuthRequired — включена ли проверка токена. Пустой токен при auth.disabled=false
// означает «не настроено», а не «пускать всех»: middleware обязан отказать, иначе
// окно ротации или потерянный токен открывали API.
func (c *Config) AuthRequired() bool {
	if c == nil {
		return false
	}
	cfgMu.RLock()
	v := !c.Auth.Disabled
	cfgMu.RUnlock()
	return v
}

// AllowLanOnly сообщает, ограничен ли доступ локальной сетью.
func (c *Config) AllowLanOnly() bool {
	if c == nil {
		return false
	}
	cfgMu.RLock()
	v := c.Auth.AllowLanOnly
	cfgMu.RUnlock()
	return v
}

// SaveTVToken атомарно обновляет токен паринга WS-remote ТВ на диске и в памяти.
func (c *Config) SaveTVToken(token string) error {
	if c == nil {
		return errors.New("конфиг не инициализирован")
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	next := c.Snapshot()
	next.TV.Token = token
	if err := next.saveLocked(next.Path); err != nil {
		return err
	}
	c.ApplyLocked(next)
	return nil
}

// NewToken генерирует новый токен (64 hex-символа), никуда его не записывая.
// Так ротация готовит значение заранее и не оставляет конфиг с пустым токеном.
func NewToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// EnsureToken генерирует токен (64 hex-символа) при первом старте и сохраняет конфиг.
// Сама берёт блокировку; для ротации используйте NewToken + SetToken под Begin/End.
func (c *Config) EnsureToken() (string, error) {
	saveMu.Lock()
	defer saveMu.Unlock()
	return c.ensureTokenLocked()
}

func (c *Config) ensureTokenLocked() (string, error) {
	if !c.AuthRequired() {
		return "", nil
	}
	if token := c.Token(); token != "" {
		return token, nil
	}
	token, err := NewToken()
	if err != nil {
		return "", err
	}
	c.SetToken(token)
	cfgMu.RLock()
	path := c.Path
	cfgMu.RUnlock()
	if path == "" {
		return token, nil
	}
	return token, c.saveLocked(path)
}

// BaseDir — корень установки: от него считаются относительные пути из конфига
// (bin/, data/, logs/, client/, config/*.generated.json).
//
// Раскладка зафиксирована в docs/05 §5: конфиг лежит в <корень>\config\orc.config.json,
// рядом с ним — bin\, data\, logs\. Поэтому корнем считается родитель каталога с конфигом.
// Если конфиг положили в другой каталог (или прямо в корень установки) — корнем становится
// сам этот каталог, поведение остаётся предсказуемым.
func (c *Config) BaseDir() string {
	var cfgPath string
	if c != nil {
		cfgMu.RLock()
		cfgPath = c.Path
		cfgMu.RUnlock()
	}
	if cfgPath == "" {
		return "."
	}
	base := filepath.Dir(cfgPath)
	if base == "" {
		base = "."
	}
	if filepath.Base(base) == "config" {
		if parent := filepath.Dir(base); parent != "" {
			return parent
		}
	}
	return base
}

// Resolve превращает путь из конфига в абсолютный (относительные — от BaseDir).
func (c *Config) Resolve(p string) string {
	if p == "" {
		return p
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.BaseDir(), p)
}

// RulesPath — путь к файлу правил с учётом базового каталога.
func (c *Config) RulesPath() string {
	if c == nil {
		return ""
	}
	cfgMu.RLock()
	p := c.Core.RulesPath
	cfgMu.RUnlock()
	return c.Resolve(p)
}

// CoreConfigPath — путь сгенерированного конфига ядра.
func (c *Config) CoreConfigPath() string {
	if c == nil {
		return ""
	}
	cfgMu.RLock()
	p := c.Core.ConfigPath
	cfgMu.RUnlock()
	return c.Resolve(p)
}

// BudgetMbps — бюджет битрейта для канала ТВ: maxLinkMbps × linkBudgetPercent / 100.
// Значение обязано совпадать с tv-profile.maxBitrateMbps (docs/06 §3, docs/04).
func (c *Config) BudgetMbps() int {
	if c == nil {
		return 0
	}
	cfgMu.RLock()
	pct := c.Playback.LinkBudgetPercent
	cfgMu.RUnlock()
	return TVProfileBudget(LinkMbpsDefault, pct)
}
