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
	"sort"
	"strings"
)

// Config — корень orc.config.json.
type Config struct {
	Version    int        `json:"version"`
	Auth       Auth       `json:"auth"`
	HTTP       HTTP       `json:"http"`
	DNS        DNS        `json:"dns"`
	Core       Core       `json:"core"`
	TorrServer TorrServer `json:"torrserver"`
	FFmpeg     FFmpeg     `json:"ffmpeg"`
	Files      Files      `json:"files"`
	Catalog    Catalog    `json:"catalog"`
	Search     Search     `json:"search"`
	Playback   Playback   `json:"playback"`
	Jobs       Jobs       `json:"jobs"`
	Log        LogCfg     `json:"log"`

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
	Kind       string     `json:"kind"`       // singbox
	Binary     string     `json:"binary"`     // bin/sing-box.exe
	ConfigPath string     `json:"configPath"` // config/core.generated.json — генерирует orc
	RulesPath  string     `json:"rulesPath"`  // config/rules.json — редактируется из приложения
	ProfilesDir string    `json:"profilesDir"`
	AutoStart  bool       `json:"autoStart"`
	KillSwitch KillSwitch `json:"killSwitch"`
}

// KillSwitch — поведение при падении ядра (docs/05 §6).
type KillSwitch struct {
	Enabled bool   `json:"enabled"`
	Action  string `json:"action"` // disable-forwarding | block-all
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
	Path         string `json:"path"`
	HWAccel      string `json:"hwaccel"`      // auto|none|qsv|nvenc
	H264Encoder  string `json:"h264Encoder"`  // auto|libx264|h264_qsv|h264_nvenc
	MaxConcurrent int   `json:"maxConcurrent"`
}

// Files — корни «полки файлов» на ПК.
type Files struct {
	Roots       []string `json:"roots"`
	ExcludeGlobs []string `json:"excludeGlobs"`
	Extensions  []string `json:"extensions"`
}

// Catalog — метаданные TMDB.
type Catalog struct {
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
	ScanCron       string `json:"scanCron"`
	PosterPrefetch bool   `json:"posterPrefetch"`
	CacheCleanupDays int  `json:"cacheCleanupDays"`
}

// LogCfg — логирование.
type LogCfg struct {
	Level          string `json:"level"`
	Dir            string `json:"dir"`
	KeepDays       int    `json:"keepDays"`
	ConnectionsLog bool   `json:"connectionsLog"`
}

// Default возвращает конфиг со значениями по умолчанию (без токена — его добавит EnsureToken).
func Default() *Config {
	return &Config{
		Version: 1,
		Auth:    Auth{AllowLanOnly: true},
		HTTP:    HTTP{APIPort: 8000, HLSPort: 8001, FilesPort: 8002, Bind: "0.0.0.0"},
		DNS: DNS{
			Enabled:   true,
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
			KillSwitch: KillSwitch{Enabled: true, Action: "disable-forwarding"},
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
		Catalog:  Catalog{Language: "ru-RU", PosterWidth: 1280, CacheDir: "data/posters"},
		Playback: Playback{LinkBudgetPercent: 70, SegmentSec: 4, PlayTimeoutSec: 20, HLSCacheSegments: 12},
		Jobs:     Jobs{ScanCron: "0 4 * * *", PosterPrefetch: true, CacheCleanupDays: 14},
		Log:      LogCfg{Level: "info", Dir: "logs", KeepDays: 14, ConnectionsLog: true},
		Browser: Browser{
			Binary: "", LaunchMode: "user-session", ProfileDir: "data/browser",
			RemoteDebugPort: 9222, ExtensionsDir: "config/extensions",
			Offscreen: true, WindowX: -3000, WindowY: 0, WindowW: 1920, WindowH: 1080,
			MuteAudio: true, HWAccel: true,
			SniffPatterns: []string{`\.m3u8`, `\.mpd`, `\.ism/Manifest`, `\.ts(\?|$)`, `\.mp4(\?|$)`},
			RecipesPath:   "config/browser.recipes.json", MaxTabs: 2, IdleStopSec: 900,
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

// Save записывает конфиг на диск (атомарно: временный файл + переименование).
func (c *Config) Save(path string) error {
	if path == "" {
		path = c.Path
	}
	if path == "" {
		return errors.New("не задан путь конфига")
	}
	b, err := json.MarshalIndent(c, "", "  ")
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

// EnsureToken генерирует токен (64 hex-символа) при первом старте и сохраняет конфиг.
func (c *Config) EnsureToken() (string, error) {
	if c.Auth.Disabled {
		return "", nil
	}
	if len(c.Auth.Token) > 0 {
		return c.Auth.Token, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	c.Auth.Token = hex.EncodeToString(buf)
	if c.Path == "" {
		return c.Auth.Token, nil
	}
	return c.Auth.Token, c.Save(c.Path)
}

// BaseDir — корень установки: от него считаются относительные пути из конфига
// (bin/, data/, logs/, client/, config/*.generated.json).
//
// Раскладка зафиксирована в docs/05 §5: конфиг лежит в <корень>\config\orc.config.json,
// рядом с ним — bin\, data\, logs\. Поэтому корнем считается родитель каталога с конфигом.
// Если конфиг положили в другой каталог (или прямо в корень установки) — корнем становится
// сам этот каталог, поведение остаётся предсказуемым.
func (c *Config) BaseDir() string {
	if c.Path == "" {
		return "."
	}
	base := filepath.Dir(c.Path)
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
func (c *Config) RulesPath() string { return c.Resolve(c.Core.RulesPath) }

// CoreConfigPath — путь сгенерированного конфига ядра.
func (c *Config) CoreConfigPath() string { return c.Resolve(c.Core.ConfigPath) }

// BudgetMbps — бюджет битрейта для канала ТВ: maxLinkMbps × linkBudgetPercent / 100.
// Значение обязано совпадать с tv-profile.maxBitrateMbps (docs/06 §3, docs/04).
func (c *Config) BudgetMbps() int { return TVProfileBudget(LinkMbpsDefault, c.Playback.LinkBudgetPercent) }
