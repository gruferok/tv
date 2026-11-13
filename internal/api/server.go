// Package api — HTTP-слой orc: роутер, мидлварь, обработчики (docs/08 — контракт целиком).
//
// Три порта (docs/08 §0):
//
//	:8000 — API и веб-морда (всё, кроме потоков);
//	:8001 — HLS-плейлисты и сегменты;
//	:8002 — раздача файлов (Range) для режима direct.
//
// Реальность: HLS и файлы отдаются теми же обработчиками, но на своих портах —
// так клиент и TorrServer не мешают друг другу, а на ТВ можно включить раздельные таймауты.
package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/browser"
	"orc/internal/catalog"
	"orc/internal/config"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/jobs"
	"orc/internal/log"
	orcnet "orc/internal/net"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/subtitles"
	"orc/internal/torrent"
	"orc/internal/tvctl"
	"orc/internal/tvlink"
	"orc/internal/version"
)

// Deps — зависимости API-слоя.
type Deps struct {
	Cfg      *config.Config
	Store    *store.Store
	Log      *log.Logger
	Jobs     *jobs.Manager
	Watchdog *jobs.Watchdog
	Files    *fsmedia.Server
	Torrent  torrent.Engine
	Registry *playback.Registry
	Resolver *playback.Resolver
	HLS      *hls.Proxy
	Subs     *subtitles.Manager
	Net      *orcnet.Manager
	Browser  *browser.Manager
	Catalog  *catalog.Service
	TV       config.TVProfile
	// Link — канал «панель ↔ приложение» (очередь команд и зеркало состояния, ADR-14).
	Link *tvlink.Hub
	// TVCtl — ТВ как устройство: WS-remote, WOL, запуск приложений (docs/12 §5.6).
	TVCtl   *tvctl.Client
	Started time.Time
}

// LogFilePath возвращает путь к текущему файлу лога.
func (d *Deps) LogFilePath() string {
	if d != nil && d.Log != nil {
		return d.Log.FilePath()
	}
	return ""
}

// Server — HTTP-сервер API.
type Server struct {
	d       *Deps
	mux     *http.ServeMux
	handler http.Handler
	subs    *subtitles.Manager
	net     *orcnet.Manager
	browser *browser.Manager
	catalog *catalog.Service

	apiSrv   *http.Server
	hlsSrv   *http.Server
	filesSrv *http.Server

	startedAt time.Time
	requests  int64
	errors    int64

	tvMu sync.RWMutex
	tv   config.TVProfile

	// favMu сериализует цикл read → modify → Set("favorites"), чтобы параллельные
	// POST /api/v1/favorites не затирали элементы друг друга (#27).
	favMu sync.Mutex

	// clientLog — кольцевой буфер сообщений клиента ТВ (POST /api/v1/client-log).
	clientLog *clientLogStore
}

// New собирает сервер и маршруты.
func New(d *Deps) *Server {
	if d.Started.IsZero() {
		d.Started = time.Now().UTC()
	}
	subsMgr := d.Subs
	if subsMgr == nil {
		subsMgr = subtitles.NewManager(d.Cfg, "", d.Log)
	}
	netMgr := d.Net
	if netMgr == nil {
		netMgr = orcnet.NewManager(d.Cfg, d.Store, d.Log, nil)
	}
	browserMgr := d.Browser
	if browserMgr == nil {
		browserMgr = browser.NewManager(d.Cfg, nil, d.Log, &browser.Options{
			Transport: browser.Transport{
				FetchVersion: func(_ context.Context, _ int) (browser.VersionInfo, error) {
					return browser.VersionInfo{}, browser.ErrBrowserDown
				},
			},
			FindBinary: func(_ string) (string, error) { return "", browser.ErrNoBrowser },
		})
	}
	catSvc := d.Catalog
	if catSvc == nil {
		catSvc = catalog.NewService(d.Cfg, d.Store, d.Torrent, d.Log, nil)
	}
	s := &Server{
		d:         d,
		mux:       http.NewServeMux(),
		subs:      subsMgr,
		net:       netMgr,
		browser:   browserMgr,
		catalog:   catSvc,
		startedAt: d.Started,
		tv:        d.TV.Clone(),
		clientLog: newClientLogStore(),
	}
	s.routes()
	return s
}

func (s *Server) tvProfile() config.TVProfile {
	s.tvMu.RLock()
	cp := s.tv.Clone()
	s.tvMu.RUnlock()
	return cp
}

func (s *Server) setTVBudget(linkBudgetPercent int) config.TVProfile {
	s.tvMu.Lock()
	s.tv.Video.MaxBitrateMbps = config.TVProfileBudget(s.tv.MaxLinkMbps, linkBudgetPercent)
	cp := s.tv.Clone()
	s.tvMu.Unlock()
	return cp
}

func (s *Server) applyTVConfig(cfg *config.Config) config.TVProfile {
	s.tvMu.Lock()
	base := config.DefaultTVProfile(cfg)
	if s.tv.MaxLinkMbps > 0 {
		base.MaxLinkMbps = s.tv.MaxLinkMbps
	}
	s.tv = config.ApplyTVOverrides(base, cfg)
	cp := s.tv.Clone()
	s.tvMu.Unlock()
	return cp
}

// routes — таблица маршрутов. Порядок и набор соответствуют docs/08.
func (s *Server) routes() {
	m := s.mux

	// 2. Служебные
	m.HandleFunc("GET /api/v1/health", s.handleHealth) // без токена
	m.HandleFunc("GET /api/v1/tv-profile", s.handleTVProfile)
	m.HandleFunc("GET /api/v1/jobs/{id}", s.handleJob)
	m.HandleFunc("GET /api/v1/meta/schema", s.handleMetaSchema)
	m.HandleFunc("GET /api/v1/config", s.handleConfigGet)
	m.HandleFunc("PUT /api/v1/config", s.handleConfigPut)

	// 3. Каталог и библиотека
	m.HandleFunc("GET /api/v1/home", s.handleHome)
	m.HandleFunc("GET /api/v1/catalog/{kind}", s.handleCatalog)
	m.HandleFunc("GET /api/v1/search", s.handleSearch)
	m.HandleFunc("GET /api/v1/files", s.handleFiles)
	m.HandleFunc("POST /api/v1/library/scan", s.handleScanStart)
	m.HandleFunc("GET /api/v1/continue", s.handleContinue)
	m.HandleFunc("GET /api/v1/history", s.handleHistory)
	m.HandleFunc("GET /api/v1/favorites", s.handleFavoritesGet)
	m.HandleFunc("POST /api/v1/favorites", s.handleFavoritesSet)

	// 4. Торренты
	m.HandleFunc("GET /api/v1/torrents", s.handleTorrentsList)
	m.HandleFunc("POST /api/v1/torrents", s.handleTorrentsAdd)
	m.HandleFunc("GET /api/v1/torrents/{hash}", s.handleTorrentGet)
	m.HandleFunc("POST /api/v1/torrents/{hash}/preload", s.handleTorrentPreload)
	m.HandleFunc("DELETE /api/v1/torrents/{hash}", s.handleTorrentDelete)
	m.HandleFunc("POST /api/v1/torrents/upload", s.handleTorrentUpload)

	// 5. Воспроизведение
	m.HandleFunc("POST /api/v1/play", s.handlePlay)
	m.HandleFunc("POST /api/v1/progress", s.handleProgress)
	m.HandleFunc("POST /api/v1/play/{session}/heartbeat", s.handleHeartbeat)
	m.HandleFunc("POST /api/v1/play/{session}/stop", s.handlePlayStop)
	m.HandleFunc("POST /api/v1/play/{session}/error", s.handlePlayError)

	// 7. Сеть и политика (Sprint 6, docs/09, docs/13)
	m.HandleFunc("GET /api/v1/net/status", s.handleNetStatus)
	m.HandleFunc("GET /api/v1/net/rules", s.handleNetRulesGet)
	m.HandleFunc("PUT /api/v1/net/rules", s.handleNetRulesPut)
	m.HandleFunc("GET /api/v1/net/rules/presets", s.handleNetRulesPresets)
	m.HandleFunc("POST /api/v1/net/check", s.handleNetCheck)
	m.HandleFunc("GET /api/v1/net/whoami", s.handleNetWhoAmI)
	m.HandleFunc("GET /api/v1/net/connections", s.handleNetConnections)
	m.HandleFunc("POST /api/v1/net/forwarding", s.handleNetForwarding)

	// 12. Управление ТВ: панель ↔ приложение (ADR-14) — docs/08 §12
	m.HandleFunc("GET /api/v1/tv/state", s.handleTVStateGet)
	m.HandleFunc("POST /api/v1/tv/state", s.handleTVStatePost)
	m.HandleFunc("GET /api/v1/tv/commands", s.handleTVCommandsPoll)
	m.HandleFunc("POST /api/v1/tv/commands", s.handleTVCommandsPost)
	// 12. Уровень ТВ (вне приложения): WS-remote Samsung (docs/12 §5.6)
	m.HandleFunc("POST /api/v1/tv/remote/key", s.handleTVRemoteKey)
	m.HandleFunc("POST /api/v1/tv/remote/app", s.handleTVRemoteApp)
	m.HandleFunc("POST /api/v1/tv/remote/browser", s.handleTVRemoteBrowser)
	m.HandleFunc("POST /api/v1/tv/power", s.handleTVPower)
	m.HandleFunc("GET /api/v1/tv/info", s.handleTVInfo)

	// 13. Фоновый браузер и онлайн-источники (Sprint 9, ADR-12/17/18) — docs/08 §13
	m.HandleFunc("POST /api/v1/browser/open", s.handleBrowserOpen)
	m.HandleFunc("GET /api/v1/browser/{id}", s.handleBrowserGet)
	m.HandleFunc("DELETE /api/v1/browser/{id}", s.handleBrowserClose)
	m.HandleFunc("POST /api/v1/browser/{id}/input", s.handleBrowserInput)
	m.HandleFunc("POST /api/v1/browser/{id}/window", s.handleBrowserWindow)
	m.HandleFunc("POST /api/v1/browser/{id}/reload-extensions", s.handleBrowserReloadExtensions)

	// 8.1 Диагностика
	m.HandleFunc("GET /api/v1/logs", s.handleLogs)
	m.HandleFunc("POST /api/v1/auth/token/rotate", s.handleRotateToken)
	m.HandleFunc("GET /api/v1/debug/metrics", s.handleDebugMetrics)
	m.HandleFunc("POST /api/v1/debug/bundle", s.handleDebugBundle)

	// 8.2 Журнал ТВ-клиента (docs/08 §8.2): причина падения на телевизоре
	// доезжает до ПК и видна в панели — у ТВ нет консоли.
	m.HandleFunc("POST /api/v1/client-log", s.handleClientLogPost)
	m.HandleFunc("GET /api/v1/client-log", s.handleClientLogGet)
	// Совместимость со сборками клиента ≤1.0.0, которые опрашивают этот путь
	// и получали 404 каждые 3-5 секунд (журнал orc — 8 800 строк в сутки).
	m.HandleFunc("GET /api/v1/ws/events", s.handleWSEvents)

	// Постеры каталога (статика из data/posters) — на :8000.
	m.HandleFunc("GET /api/v1/art/{name}", s.handleArt)

	// 9. Потоковые эндпоинты (тех же сессий, но на портах :8001/:8002)
	m.HandleFunc("GET /api/v1/file/{id}", s.handleFileByID) // :8002, Range
	// {file...} — вложенные пути TorrServer: seg/1.m4s, subs/ru.m3u8, init.mp4.
	// Один {file} отдавал на них 404 (ревью 2026-10-29, C07).
	m.HandleFunc("GET /api/v1/hls/{session}/{file...}", s.handleHLSFile) // :8001
	m.HandleFunc("GET /api/v1/subs/{session}/{lang}", s.handleSubsGet)   // :8001

	// Веб-морда (статика) — на :8000
	m.Handle("/", s.webUI())

	// Общий обработчик с мидлварями.
	s.handler = s.chain(m)
}

// chain навешивает мидлварь: recover → лог → CORS → авторизация.
func (s *Server) chain(h http.Handler) http.Handler {
	return s.recoverMW(s.logMW(s.corsMW(s.authMW(h))))
}

// Start поднимает три листенера.
func (s *Server) Start() error {
	cfg := s.d.Cfg.Snapshot()
	if cfg == nil {
		cfg = config.Default()
	}
	apiAddr := net.JoinHostPort(cfg.HTTP.Bind, strconv.Itoa(cfg.HTTP.APIPort))
	hlsAddr := net.JoinHostPort(cfg.HTTP.Bind, strconv.Itoa(cfg.HTTP.HLSPort))
	filesAddr := net.JoinHostPort(cfg.HTTP.Bind, strconv.Itoa(cfg.HTTP.FilesPort))

	apiLn, err := net.Listen("tcp", apiAddr)
	if err != nil {
		return fmt.Errorf("порт %d занят (%v) — проверьте: Get-NetTCPConnection -LocalPort %d", cfg.HTTP.APIPort, err, cfg.HTTP.APIPort)
	}
	hlsLn, err := net.Listen("tcp", hlsAddr)
	if err != nil {
		_ = apiLn.Close()
		return fmt.Errorf("порт %d занят: %w", cfg.HTTP.HLSPort, err)
	}
	filesLn, err := net.Listen("tcp", filesAddr)
	if err != nil {
		_ = apiLn.Close()
		_ = hlsLn.Close()
		return fmt.Errorf("порт %d занят: %w", cfg.HTTP.FilesPort, err)
	}

	s.apiSrv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	s.hlsSrv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	s.filesSrv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}

	go func() { s.serve(s.apiSrv, apiLn, "api") }()
	go func() { s.serve(s.hlsSrv, hlsLn, "hls") }()
	go func() { s.serve(s.filesSrv, filesLn, "files") }()

	if s.d.Log != nil {
		s.d.Log.Info("HTTP-серверы запущены",
			"api", apiAddr, "hls", hlsAddr, "files", filesAddr, "version", version.String())
	}
	return nil
}

func (s *Server) serve(srv *http.Server, ln net.Listener, name string) {
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && s.d.Log != nil {
		s.d.Log.Error("HTTP-сервер остановился", "role", name, "err", err.Error())
	}
}

// Shutdown останавливает все листенеры.
func (s *Server) Shutdown(ctx context.Context) {
	for _, srv := range []*http.Server{s.apiSrv, s.hlsSrv, s.filesSrv} {
		if srv == nil {
			continue
		}
		_ = srv.Shutdown(ctx)
	}
	if s.browser != nil {
		s.browser.StopAll()
	}
}

// Requests — счётчик обработанных запросов (для /debug/metrics).
func (s *Server) Requests() int64 { return atomic.LoadInt64(&s.requests) }

// Errors — счётчик ответов 5xx.
func (s *Server) Errors() int64 { return atomic.LoadInt64(&s.errors) }

// hostOf определяет адрес ПК, по которому к нам пришёл клиент (для ссылок на потоки).
// ТВ приходит на конкретный IP ПК, поэтому именно этот адрес и нужно писать в ссылки.
func hostOf(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil && h != "" {
		return h
	}
	if r.Host != "" && !strings.Contains(r.Host, ":") {
		return r.Host
	}
	// За прокси/в тестах: берём адрес локального интерфейса, к которому подключились.
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, _, err := net.SplitHostPort(addr.String()); err == nil {
			return h
		}
	}
	return "127.0.0.1"
}
