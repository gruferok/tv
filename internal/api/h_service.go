package api

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"time"

	"orc/internal/config"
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
	resp := HealthResponse{
		ORC:       "ok",
		Version:   version.String(),
		UptimeSec: int64(time.Since(s.startedAt).Seconds()),
		Net: HealthNet{
			LinkMbps: s.d.TV.MaxLinkMbps,
			// Forwarding/kill-switch появятся вместе с сетевым контуром (Sprint 6):
			// до тех пор честно сообщаем клиенту, что состояние неизвестно.
			Forwarding: "unknown",
			LanIf:      "",
		},
	}
	resp.TorrServer = "down"
	if s.d.Torrent != nil {
		if err := s.d.Torrent.Health(ctx); err == nil {
			resp.TorrServer = "ok"
		} else if err.Error() != "" {
			resp.TorrServer = "degraded"
		}
	} else {
		resp.TorrServer = "unknown"
	}
	// Ядро и DNS-сервис ещё не реализованы (Sprint 6) — сообщаем как unknown, а не ok.
	resp.Core = "unknown"
	resp.DNS = "unknown"
	if !s.d.Cfg.DNS.Enabled {
		resp.DNS = "disabled"
	}

	status := http.StatusOK
	if resp.TorrServer == "down" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// handleTVProfile — GET /api/v1/tv-profile.
func (s *Server) handleTVProfile(w http.ResponseWriter, r *http.Request) {
	p := s.d.TV
	writeJSON(w, http.StatusOK, TVProfileResponse{
		TVProfile: p,
		BudgetHint: "maxBitrateMbps = maxLinkMbps × playback.linkBudgetPercent / 100 = " +
			"90 × " + itoa(s.d.Cfg.Playback.LinkBudgetPercent) + " % (менять только вместе с конфигом)",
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
	disabled, token := s.d.Cfg.AuthState()
	writeJSON(w, http.StatusOK, MetaSchemaResponse{
		APIVersion:   "v1",
		ORCVersion:   version.String(),
		AuthDisabled: disabled || token == "",
		ErrorCodes: []string{
			CodeBadRequest, CodeAuthFailed, CodeNotFound, CodeConflict, CodeTVUnsupported,
			CodeBitrateTooHigh, CodeSourceNotReady, CodeTorrentNoPieces, CodeInternal,
			CodeNetRuleBlocked, CodeUpstreamDown, CodeNotImplemented,
		},
		Modes:  []string{"direct", "remux", "transcode"},
		States: []string{"queued", "running", "done", "failed", "cancelled"},
		Ports: map[string]int{
			"api":   s.d.Cfg.HTTP.APIPort,
			"hls":   s.d.Cfg.HTTP.HLSPort,
			"files": s.d.Cfg.HTTP.FilesPort,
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
type playbackConfigPatch struct {
	LinkBudgetPercent *int `json:"linkBudgetPercent"`
	SegmentSec        *int `json:"segmentSec"`
	PlayTimeoutSec    *int `json:"playTimeoutSec"`
	HLSCacheSegments  *int `json:"hlsCacheSegments"`
}

type logConfigPatch struct {
	Level          *string `json:"level"`
	Dir            *string `json:"dir"`
	KeepDays       *int    `json:"keepDays"`
	ConnectionsLog *bool   `json:"connectionsLog"`
}

func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Files    *config.Files        `json:"files,omitempty"`
		Playback *playbackConfigPatch `json:"playback,omitempty"`
		Log      *logConfigPatch      `json:"log,omitempty"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	cfg := s.d.Cfg
	/* Сначала проверяем ВСЁ, потом применяем: раньше files применялись до
	   проверки playback, и ответ 400 «ничего не сохранено» оставлял изменённые
	   в памяти корни (ревью 10 от 25.10.2026, п.7.1). */
	if req.Files != nil && len(req.Files.Roots) == 0 {
		s.writeError(w, r, errBadRequest("files.roots не может быть пустым — иначе «полка» станет недоступной"))
		return
	}
	if req.Playback != nil && req.Playback.LinkBudgetPercent != nil && (*req.Playback.LinkBudgetPercent <= 0 || *req.Playback.LinkBudgetPercent > 100) {
		s.writeError(w, r, errBadRequest("playback.linkBudgetPercent должен быть 1..100"))
		return
	}
	/* Сначала готовим и сохраняем копию, затем публикуем её в памяти и
	   зависимостях. Ошибка валидации/I/O не должна менять активное состояние. */
	cfg.Begin()
	defer cfg.End()
	candidate := *cfg
	if req.Files != nil {
		// Частичное обновление: веб-морда присылает только roots, и раньше это
		// стирало extensions/excludeGlobs в конфиге (пустой список расширений
		// означал «после перезапуска полка пустая»). Незаполненные поля
		// сохраняем прежними — правка папок не должна ломать остальное.
		merged := *req.Files
		if merged.Extensions == nil || len(merged.Extensions) == 0 {
			merged.Extensions = candidate.Files.Extensions
		}
		if merged.ExcludeGlobs == nil {
			merged.ExcludeGlobs = candidate.Files.ExcludeGlobs
		}
		candidate.Files = merged
	}
	if req.Playback != nil {
		mergePlaybackPatch(&candidate.Playback, *req.Playback)
	}
	if req.Log != nil {
		mergeLogPatch(&candidate.Log, *req.Log)
	}
	if err := candidate.Validate(); err != nil {
		s.writeError(w, r, errBadRequest("некорректный конфиг: %v", err))
		return
	}
	candidateTV := s.d.TV
	if req.Playback != nil {
		candidateTV.Video.MaxBitrateMbps = config.TVProfileBudget(candidateTV.MaxLinkMbps, candidate.Playback.LinkBudgetPercent)
	}
	if err := candidate.SaveLocked(candidate.Path); err != nil {
		s.writeError(w, r, errInternal(err))
		return
	}
	*cfg = candidate
	if req.Files != nil && s.d.Files != nil {
		s.d.Files.SetRoots(candidate.Files.Roots, candidate.Files.ExcludeGlobs, candidate.Files.Extensions)
	}
	if req.Playback != nil {
		s.d.TV = candidateTV
		if s.d.Resolver != nil {
			s.d.Resolver.SetProfile(candidateTV)
		}
	}
	if s.d.Log != nil {
		s.d.Log.Info("конфиг обновлён через API",
			"files.roots", candidate.Files.Roots, "budgetMbps", candidateTV.Video.MaxBitrateMbps)
	}
	writeJSON(w, http.StatusOK, s.maskedConfig())
}

func mergePlaybackPatch(dst *config.Playback, patch playbackConfigPatch) {
	if patch.LinkBudgetPercent != nil {
		dst.LinkBudgetPercent = *patch.LinkBudgetPercent
	}
	if patch.SegmentSec != nil {
		dst.SegmentSec = 4
	} // поддерживается только 4 с
	if patch.PlayTimeoutSec != nil {
		dst.PlayTimeoutSec = *patch.PlayTimeoutSec
	}
	if patch.HLSCacheSegments != nil {
		dst.HLSCacheSegments = *patch.HLSCacheSegments
	}
}

func mergeLogPatch(dst *config.LogCfg, patch logConfigPatch) {
	if patch.Level != nil {
		dst.Level = *patch.Level
	}
	if patch.Dir != nil {
		dst.Dir = *patch.Dir
	}
	if patch.KeepDays != nil {
		dst.KeepDays = *patch.KeepDays
	}
	if patch.ConnectionsLog != nil {
		dst.ConnectionsLog = *patch.ConnectionsLog
	}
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
	writeJSON(w, http.StatusOK, DebugMetricsResponse{
		UptimeSec:   int64(time.Since(s.startedAt).Seconds()),
		Requests:    s.Requests(),
		Errors5xx:   s.Errors(),
		Goroutines:  runtime.NumGoroutine(),
		HeapAllocMb: float64(mem.HeapAlloc) / (1024 * 1024),
		Jobs:        jobStates,
		Sessions:    sessions,
		BudgetMbps:  s.d.TV.Video.MaxBitrateMbps,
	})
}

// handleDebugBundle — POST /api/v1/debug/bundle: zip со снимком для разбора проблем.
// В архив не попадают секреты: конфиг отдаётся через maskedConfig(), логи уже
// прошли маскирование в логгере (docs/06 §13, docs/08 §8.1).
func (s *Server) handleDebugBundle(w http.ResponseWriter, r *http.Request) {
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
	torr := map[string]any{"addr": s.d.Cfg.TorrServer.Addr, "fails": 0, "lastOK": ""}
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
			"ports":       map[string]int{"api": s.d.Cfg.HTTP.APIPort, "hls": s.d.Cfg.HTTP.HLSPort, "files": s.d.Cfg.HTTP.FilesPort},
			"tvProfile":   s.d.TV,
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
	cfg := s.d.Cfg
	return ConfigResponse{
		Version: cfg.Version,
		HTTP:    cfg.HTTP,
		DNS:     cfg.DNS,
		Core:    cfg.Core,
		Files:   cfg.Files,
		Catalog: maskedCatalog{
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
