package api

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"orc/internal/config"
	orcnet "orc/internal/net"
	"orc/internal/torrent"
	"orc/internal/version"
)

// errNoJobs — менеджер задач не инициализирован (не должен случаться в проде, но лучше честный 500).
var errNoJobs = errors.New("менеджер задач не инициализирован")

// errNoTVLink — канал «панель ↔ приложение» не инициализирован (не должен случаться в проде).
var errNoTVLink = errors.New("канал управления ТВ не инициализирован")

// handleHealth — GET /api/v1/health (без токена).
//
// Значения: "ok" | "degraded" | "down". ТВ показывает по ним светофор на экране «Диагностика».
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.d.Cfg.Snapshot()
	tv := s.tvProfile()
	resp := HealthResponse{
		ORC:       "ok",
		Version:   version.String(),
		UptimeSec: int64(time.Since(s.startedAt).Seconds()),
		Net: HealthNet{
			LinkMbps:   tv.MaxLinkMbps,
			Forwarding: "unknown",
			LanIf:      "",
		},
	}
	if cfg != nil && cfg.Delivery.Mode != "" {
		resp.Net.Delivery = cfg.Delivery.Mode
	}
	resp.TorrServer = "down"
	if s.d.Torrent != nil {
		// «down» — TorrServer не слушает порт (ErrNotRunning), это 503;
		// любая другая ошибка (таймаут, 500 мотора) — «degraded», orc работает
		// и остальное доступно (ревью 2026-10-29, C16).
		switch err := s.d.Torrent.Health(ctx); {
		case err == nil:
			resp.TorrServer = "ok"
		case errors.Is(err, torrent.ErrNotRunning):
			resp.TorrServer = "down"
			resp.TorrServerError = err.Error()
		default:
			resp.TorrServer = "degraded"
			resp.TorrServerError = err.Error()
		}
	} else {
		resp.TorrServer = "unknown"
	}
	resp.Core = "unknown"
	resp.DNS = "unknown"
	if cfg != nil && !cfg.DNS.Enabled {
		resp.DNS = "disabled"
	}
	if s.net != nil {
		resp.Net.Forwarding = s.net.ForwardingState()
		resp.Net.LanIf = s.net.PrimaryLANIf()
		resp.Core = s.net.CoreHealth(ctx)
		ks := s.net.KillSwitch().Snapshot()
		resp.KillSwitch = &ks
		resp.Net.KillSwitch = ks.State
		if ks.State == orcnet.KillSwitchTripped {
			resp.ORC = "degraded"
		}
		dnsSnap := s.net.DNSSnapshot()
		switch dnsSnap.State {
		case "ok":
			resp.DNS = "ok"
		case "error":
			resp.DNS = "down"
			resp.DNSError = dnsSnap.LastError
		case "disabled":
			resp.DNS = "disabled"
		case "down":
			resp.DNS = "down"
		}
	}

	// Браузер и ffmpeg: явные состояния и причины деградации (P-30).
	if s.browser != nil {
		bs := s.browser.Health()
		resp.Browser = bs.State
		resp.BrowserError = bs.Reason
	} else {
		resp.Browser = "unknown"
	}
	resp.FFmpeg, resp.FFmpegError = probeFFmpegHealth(cfg)

	services := map[string]HealthServiceDTO{
		"torrserver": {State: resp.TorrServer, Reason: resp.TorrServerError},
		"core":       {State: resp.Core, Reason: resp.CoreError},
		"dns":        {State: resp.DNS, Reason: resp.DNSError},
		"browser":    {State: resp.Browser, Reason: resp.BrowserError},
		"ffmpeg":     {State: resp.FFmpeg, Reason: resp.FFmpegError},
	}
	if s.browser != nil {
		bs := s.browser.Health()
		svc := services["browser"]
		if bs.Restarts > 0 {
			svc.Restarts = bs.Restarts
		}
		if !bs.LastRestartAt.IsZero() {
			svc.LastRestartAt = bs.LastRestartAt.UTC().Format(time.RFC3339)
		}
		services["browser"] = svc
	}
	if s.d.Watchdog != nil {
		for name, ws := range s.d.Watchdog.Snapshot() {
			svc := services[name]
			if svc.State == "" {
				svc.State = ws.State
			}
			if ws.State == "degraded" && svc.State == "ok" {
				svc.State = "degraded"
			}
			if svc.Reason == "" && ws.Reason != "" {
				svc.Reason = ws.Reason
			}
			if ws.Restarts > svc.Restarts {
				svc.Restarts = ws.Restarts
			}
			if !ws.LastRestartAt.IsZero() {
				svc.LastRestartAt = ws.LastRestartAt.UTC().Format(time.RFC3339)
			}
			services[name] = svc
		}
	}
	resp.Services = services

	if resp.TorrServer == "degraded" || resp.Core == "degraded" || resp.DNS == "degraded" {
		resp.ORC = "degraded"
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	resp.Memory = &HealthMemoryDTO{
		AllocBytes: mem.Alloc,
		SysBytes:   mem.Sys,
		Soak30m:    "runtime",
		Note:       "30-минутный прогон без роста памяти выполняется на физическом стенде (runtime)",
	}

	status := http.StatusOK
	if resp.TorrServer == "down" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

func probeFFmpegHealth(cfg *config.Config) (string, string) {
	if cfg == nil {
		return "unknown", ""
	}
	configured := strings.TrimSpace(cfg.FFmpeg.Path)
	if configured != "" {
		resolved := cfg.Resolve(configured)
		if st, err := os.Stat(resolved); err == nil && !st.IsDir() {
			return "ok", ""
		}
		if _, err := exec.LookPath(configured); err == nil {
			return "ok", ""
		}
		if _, err := exec.LookPath(filepath.Base(configured)); err == nil {
			return "ok", ""
		}
	}
	for _, cand := range []string{"ffmpeg", "ffmpeg.exe"} {
		if _, err := exec.LookPath(cand); err == nil {
			return "ok", ""
		}
	}
	return "degraded", "исполняемый файл ffmpeg не найден — доступен только режим direct без транскода"
}

// handleTVProfile — GET /api/v1/tv-profile.
func (s *Server) handleTVProfile(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Cfg.Snapshot()
	pct := 0
	if cfg != nil {
		pct = cfg.Playback.LinkBudgetPercent
	}
	p := s.tvProfile()
	writeJSON(w, http.StatusOK, TVProfileResponse{
		TVProfile: p,
		BudgetHint: "maxBitrateMbps = maxLinkMbps × playback.linkBudgetPercent / 100 = " +
			"90 × " + itoa(pct) + " % (менять только вместе с конфигом)",
	})
}

// handleJob — GET /api/v1/jobs/{id}.
func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		s.writeError(w, r, errBadRequest("не указан идентификатор задачи"))
		return
	}
	if s.d.Jobs == nil {
		s.writeError(w, r, errInternal(errNoJobs))
		return
	}
	job, ok := s.d.Jobs.Get(id)
	if !ok {
		s.writeError(w, r, errNotFound("задача "+id))
		return
	}
	writeJSON(w, http.StatusOK, JobResponse(job))
}

// handleMetaSchema — GET /api/v1/meta/schema.
func (s *Server) handleMetaSchema(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Cfg.Snapshot()
	var apiPort, hlsPort, filesPort int
	if cfg != nil {
		apiPort, hlsPort, filesPort = cfg.HTTP.APIPort, cfg.HTTP.HLSPort, cfg.HTTP.FilesPort
	}
	writeJSON(w, http.StatusOK, MetaSchemaResponse{
		APIVersion:   "v1",
		ORCVersion:   version.String(),
		AuthDisabled: !s.d.Cfg.AuthRequired(),
		ErrorCodes: []string{
			CodeBadRequest, CodeAuthFailed, CodeNotFound, CodeConflict, CodeTVUnsupported,
			CodeBitrateTooHigh, CodeSourceNotReady, CodeTorrentNoPieces, CodeInternal,
			CodeNetRuleBlocked, CodeUpstreamDown, CodeNotImplemented,
			CodeForwardingDisabled, CodeValidationError,
		},
		Modes:  []string{"direct", "remux", "transcode"},
		States: []string{"queued", "running", "done", "failed", "cancelled"},
		Ports: map[string]int{
			"api":   apiPort,
			"hls":   hlsPort,
			"files": filesPort,
			"dns":   53,
		},
	})
}

// handleConfigGet — GET /api/v1/config: конфиг без секретов.
func (s *Server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.maskedConfig())
}

// handleConfigPut — PUT /api/v1/config: правка «живых» настроек из веб-морды.
// Секреты (токен, пароль TorrServer, ключи) через этот эндпоинт не меняются.
func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Files    *config.Files    `json:"files,omitempty"`
		Playback *config.Playback `json:"playback,omitempty"`
		Log      *config.LogCfg   `json:"log,omitempty"`
		TV       *struct {
			HDR10                  *string `json:"hdr10,omitempty"`
			DisableHEVC            *bool   `json:"disableHevc,omitempty"`
			DisableH264            *bool   `json:"disableH264,omitempty"`
			MaxBitrateOverrideMbps *int    `json:"maxBitrateOverrideMbps,omitempty"`
		} `json:"tv,omitempty"`
		Delivery *struct {
			Mode      *string `json:"mode,omitempty"`
			ProxyAddr *string `json:"proxyAddr,omitempty"`
		} `json:"delivery,omitempty"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	runtimeCfg := s.d.Cfg
	if req.Files != nil && len(req.Files.Roots) == 0 {
		s.writeError(w, r, errBadRequest("files.roots не может быть пустым — иначе «полка» станет недоступной"))
		return
	}
	/* Изменения готовятся в глубокой копии и публикуются в runtime только после
	   успешной записи на диск: проверка → запись → применение (roots, профиль
	   ТВ). Раньше merge шёл прямо в s.d.Cfg (Deps.Cfg — указатель, копия
	   структуры была лишь вторым указателем на тот же объект), поэтому ветки
	   «отката» правили тот же самый конфиг, а ошибка SaveLocked давала 500 при
	   уже изменённом runtime — рассинхрония памяти и диска (ревью 2026-10-29 и
	   2026-11-12, C11). Копия к тому же исключает гонку с читателями s.d.Cfg
	   вне saveMu: пока идёт merge и запись, живой конфиг не меняется вовсе. */
	runtimeCfg.Begin()
	defer runtimeCfg.End()

	cfg := runtimeCfg.Snapshot()
	changedFiles, changedPlayback, changedTV, changedLog := false, false, false, false
	if req.Files != nil {
		// Частичное обновление: веб-морда присылает только roots, и раньше это
		// стирало extensions/excludeGlobs в конфиге (пустой список расширений
		// означал «после перезапуска полка пустая»). Незаполненные поля
		// сохраняем прежними — правка папок не должна ломать остальное.
		merged := *req.Files
		if len(merged.Extensions) == 0 {
			merged.Extensions = cfg.Files.Extensions
		}
		if merged.ExcludeGlobs == nil {
			merged.ExcludeGlobs = cfg.Files.ExcludeGlobs
		}
		cfg.Files = merged
		changedFiles = true
	}
	if req.Playback != nil {
		// Тоже частичное обновление: PUT только с linkBudgetPercent раньше
		// обнулял playTimeoutSec и hlsCacheSegments.
		merged := *req.Playback
		if merged.PlayTimeoutSec <= 0 {
			merged.PlayTimeoutSec = cfg.Playback.PlayTimeoutSec
		}
		if merged.HLSCacheSegments <= 0 {
			merged.HLSCacheSegments = cfg.Playback.HLSCacheSegments
		}
		merged.SegmentSec = 4 // поддерживается только 4 с (см. конфиг)
		cfg.Playback = merged
		changedPlayback = true
	}
	if req.Log != nil {
		merged := *req.Log
		if merged.Level == "" {
			merged.Level = cfg.Log.Level
		}
		if merged.Dir == "" {
			merged.Dir = cfg.Log.Dir
		}
		if merged.KeepDays <= 0 {
			merged.KeepDays = cfg.Log.KeepDays
		}
		cfg.Log = merged
		changedLog = true
	}
	if req.TV != nil {
		if req.TV.HDR10 != nil {
			cfg.TV.HDR10 = *req.TV.HDR10
		}
		if req.TV.DisableHEVC != nil {
			cfg.TV.DisableHEVC = *req.TV.DisableHEVC
		}
		if req.TV.DisableH264 != nil {
			cfg.TV.DisableH264 = *req.TV.DisableH264
		}
		if req.TV.MaxBitrateOverrideMbps != nil {
			cfg.TV.MaxBitrateOverrideMbps = *req.TV.MaxBitrateOverrideMbps
		}
		changedTV = true
	}
	if req.Delivery != nil {
		if req.Delivery.Mode != nil {
			cfg.Delivery.Mode = strings.TrimSpace(*req.Delivery.Mode)
		}
		if req.Delivery.ProxyAddr != nil {
			cfg.Delivery.ProxyAddr = strings.TrimSpace(*req.Delivery.ProxyAddr)
		}
	}
	// Полная проверка конфига до записи: точечные проверки выше не покрывали
	// диапазоны портов и прочие инварианты (ревью 2026-10-29, C11).
	if err := cfg.Validate(); err != nil {
		s.writeError(w, r, errBadRequest(err.Error()))
		return
	}
	if err := cfg.SaveLocked(cfg.Path); err != nil {
		s.writeError(w, r, errInternal(err))
		return
	}
	// Запись удалась — публикуем изменения в живой конфиг под cfgMu.Lock()
	// (мы всё ещё под saveMu): глубокая копия исключает разделяемые слайсы и
	// гонку данных с конкурентными читателями.
	runtimeCfg.ApplyLocked(cfg)
	if s.net != nil {
		s.net.SyncConfig(runtimeCfg)
	}
	if changedFiles && s.d.Files != nil {
		s.d.Files.SetRoots(cfg.Files.Roots, cfg.Files.ExcludeGlobs, cfg.Files.Extensions)
		// Уже открытые сессии могли читать файлы, которые новыми корнями
		// запрещены: останавливаем их, иначе ffmpeg продолжит отдавать поток
		// из папки, которой больше нет в настройках (ревью 2026-10-29, C03).
		s.revokeSessionsOutsideRoots()
	}
	budgetMbps := s.tvProfile().Video.MaxBitrateMbps
	if changedPlayback || changedTV {
		tv := s.applyTVConfig(cfg)
		budgetMbps = tv.Video.MaxBitrateMbps
		/* Resolver держит свою копию профиля: без этого новый бюджет канала и
		   оверрайды декодера применялись бы к решениям о direct/remux/transcode
		   только после перезапуска orc (ревью 25.10.2026, раунд 9). */
		if s.d.Resolver != nil {
			s.d.Resolver.SetProfile(tv)
		}
	}
	if s.d.Log != nil {
		if changedLog {
			s.d.Log.SetLevel(cfg.Log.Level)
		}
		s.d.Log.Info("конфиг обновлён через API",
			"files.roots", cfg.Files.Roots, "budgetMbps", budgetMbps)
	}
	writeJSON(w, http.StatusOK, s.maskedConfig())
}

// handleDebugMetrics — GET /api/v1/debug/metrics.
func (s *Server) handleDebugMetrics(w http.ResponseWriter, r *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	jobStates := map[string]int{}
	if s.d.Jobs != nil {
		for _, j := range s.d.Jobs.List(50) {
			jobStates[j.State]++
		}
	}
	sessions := 0
	if s.d.Registry != nil {
		sessions = len(s.d.Registry.List())
	}
	tv := s.tvProfile()
	writeJSON(w, http.StatusOK, DebugMetricsResponse{
		UptimeSec:   int64(time.Since(s.startedAt).Seconds()),
		Requests:    s.Requests(),
		Errors5xx:   s.Errors(),
		Goroutines:  runtime.NumGoroutine(),
		HeapAllocMb: float64(mem.HeapAlloc) / (1024 * 1024),
		Jobs:        jobStates,
		Sessions:    sessions,
		BudgetMbps:  tv.Video.MaxBitrateMbps,
	})
}

// handleDebugBundle — POST /api/v1/debug/bundle: zip со снимком для разбора проблем.
// В архив не попадают секреты: конфиг отдаётся через maskedConfig(), логи уже
// прошли маскирование в логгере (docs/06 §13, docs/08 §8.1).
func (s *Server) handleDebugBundle(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Cfg.Snapshot()
	if cfg == nil {
		cfg = &config.Config{}
	}
	tv := s.tvProfile()
	sessions := []SessionDTO{}
	if s.d.Registry != nil {
		for _, sess := range s.d.Registry.List() {
			sessions = append(sessions, SessionDTO{
				Session: sess.ID, Mode: sess.Mode, State: sess.State, PositionSec: sess.PositionSec,
				GeneratedAt: sess.CreatedAt,
			})
		}
	}
	logs := []LogEntryDTO{}
	if s.d.Log != nil {
		for _, e := range s.d.Log.Recent(200) {
			logs = append(logs, LogEntryDTO{Time: e.Time, Level: e.Level, Msg: e.Msg, Attrs: e.Attrs})
		}
	}
	jobList := []JobResponse{}
	if s.d.Jobs != nil {
		jobList = s.d.Jobs.List(20)
	}
	torr := map[string]any{"addr": cfg.TorrServer.Addr, "fails": 0, "lastOK": ""}
	if c, ok := s.d.Torrent.(*torrent.Client); ok {
		torr["fails"] = c.Fails()
		torr["lastOK"] = c.LastOK().Format(time.RFC3339)
	}

	bundle := DebugBundleResponse{
		Version:  version.String(),
		Config:   s.maskedConfig(),
		Logs:     logs,
		Jobs:     jobList,
		Sessions: sessions,
		Torrent:  torr,
	}
	files := map[string]any{
		"bundle.json": bundle,
		"meta.json": map[string]any{
			"generatedAt": time.Now().UTC().Format(time.RFC3339),
			"orc":         version.String(),
			"ports":       map[string]int{"api": cfg.HTTP.APIPort, "hls": cfg.HTTP.HLSPort, "files": cfg.HTTP.FilesPort},
			"tvProfile":   tv,
		},
	}

	filename := "orc-bundle-" + time.Now().Format("20060102-150405") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	w.Header().Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	for name, payload := range files {
		entry, err := zw.Create(name)
		if err != nil {
			break
		}
		enc := json.NewEncoder(entry)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			break
		}
	}
	if err := zw.Close(); err != nil && s.d.Log != nil {
		s.d.Log.Warn("не удалось сформировать zip-бандл", "err", err.Error())
	}
}

func (s *Server) maskedConfig() ConfigResponse {
	cfg := s.d.Cfg.Snapshot()
	if cfg == nil {
		cfg = &config.Config{}
	}
	return ConfigResponse{
		Version:  cfg.Version,
		HTTP:     cfg.HTTP,
		DNS:      cfg.DNS,
		Core:     cfg.Core,
		Delivery: cfg.Delivery,
		Files:    cfg.Files,
		Catalog: maskedCatalog{
			Provider: cfg.Catalog.Provider, BaseURL: cfg.Catalog.BaseURL,
			Language: cfg.Catalog.Language, PosterWidth: cfg.Catalog.PosterWidth,
			CacheDir: cfg.Catalog.CacheDir, HasTMDBKey: cfg.Catalog.TMDBKey != "",
		},
		Search: maskSearch{Indexers: indexerNames(cfg)},
		TorrServer: maskedTorr{
			Addr: cfg.TorrServer.Addr, CacheSizeMb: cfg.TorrServer.CacheSizeMb,
			DiskCacheMb: cfg.TorrServer.DiskCacheMb, PreloadPercent: cfg.TorrServer.PreloadPercent,
			DisableUpload: cfg.TorrServer.DisableUpload,
		},
		FFmpeg:   cfg.FFmpeg,
		Playback: cfg.Playback,
		Jobs:     cfg.Jobs,
		Log:      cfg.Log,
	}
}

// LogFilePath — путь текущего файла лога (для веб-морды).
func (s *Server) LogFilePath() string {
	if s.d.Log == nil {
		return ""
	}
	return s.d.Log.FilePath()
}

func indexerNames(cfg *config.Config) []string {
	out := make([]string, 0, len(cfg.Search.Torznab))
	for _, i := range cfg.Search.Torznab {
		out = append(out, i.Name)
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// revokeSessionsOutsideRoots останавливает HLS/файловые сессии, чьи источники
// больше не входят в разрешённые корни (после правки files.roots).
func (s *Server) revokeSessionsOutsideRoots() {
	if s.d == nil || s.d.Registry == nil || s.d.Files == nil || s.d.Store == nil {
		return
	}
	ctx := context.Background()
	for _, sess := range s.d.Registry.List() {
		if sess.SourceType != "file" || sess.SourceID == "" {
			continue
		}
		src, err := s.d.Store.Media.Source(ctx, sess.SourceID)
		if err != nil || s.d.Files.Allowed(src.Path) {
			continue
		}
		if s.d.HLS != nil {
			s.d.HLS.Stop(sess.ID)
		}
		s.d.Registry.Remove(sess.ID)
		if s.d.Store.Playback != nil {
			_ = s.d.Store.Playback.Finish(ctx, sess.ID, 0, 0)
		}
		if s.d.Log != nil {
			s.d.Log.Warn("сессия остановлена: источник вне новых roots", "session", sess.ID, "sourceId", sess.SourceID)
		}
	}
}
