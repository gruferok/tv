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
	if s.d.Torrent != nil {
		resp.TorrServer = torrentStatus(s.d.Torrent.Health(ctx))
	} else {
		resp.TorrServer = "unknown"
	}
	// Ядро и DNS-сервис ещё не реализованы (Sprint 6) — сообщаем как unknown, а не ok.
	resp.Core = "unknown"
	resp.DNS = "unknown"
	if !s.d.Cfg.DNS.Enabled {
		resp.DNS = "disabled"
	}

	/* Всегда 200: /health — это отчёт о состоянии, а не проба живости.
	   Клиент (client/js/api.js) любая не-2xx превращает в «Связи нет с orc», поэтому
	   503 при лежащем TorrServer скрывал бы от пользователя полезную картину
	   «orc ok, торрент-мотор down» и подменял её сетевой ошибкой. */
	writeJSON(w, http.StatusOK, resp)
}

// torrentStatus переводит ошибку TorrServer в значение поля torrserver.
//
// Раньше условие было `err.Error() != ""` — а у ненулевой ошибки оно истинно
// всегда, поэтому «down» не выставлялся никогда, и лежащий TorrServer выглядел
// как «degraded» (жёлтый индикатор вместо красного, находки 2, 7, 10).
func torrentStatus(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, torrent.ErrNotRunning):
		return "down"
	default:
		return "degraded"
	}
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
	writeJSON(w, http.StatusOK, MetaSchemaResponse{
		APIVersion:   "v1",
		ORCVersion:   version.String(),
		AuthDisabled: s.d.Cfg.Auth.Disabled || s.d.Cfg.Auth.Token == "",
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
//
// Порядок жёсткий: собрать кандидата (merge с текущим конфигом) → проверить его
// целиком (Validate) → применить в память → записать файл. Если запись не удалась,
// память откатывается: раньше половина правок уже была применена, файл оставался
// старым, и orc жил с конфигом, которого нет на диске до перезапуска.
func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Files    *config.Files    `json:"files,omitempty"`
		Playback *config.Playback `json:"playback,omitempty"`
		Log      *config.LogCfg   `json:"log,omitempty"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	cfg := s.d.Cfg
	cand := *cfg // кандидат: массивы общие, но поля заменяем целиком
	if req.Files != nil {
		if len(req.Files.Roots) == 0 {
			s.writeError(w, r, errBadRequest("files.roots не может быть пустым — иначе «полка» станет недоступной"))
			return
		}
		merged := *req.Files
		// Частичное обновление: веб-морда присылает только roots, и раньше это
		// стирало extensions/excludeGlobs в конфиге (пустой список расширений
		// означал «после перезапуска полка пустая»).
		if len(merged.Extensions) == 0 {
			merged.Extensions = cfg.Files.Extensions
		}
		if merged.ExcludeGlobs == nil {
			merged.ExcludeGlobs = cfg.Files.ExcludeGlobs
		}
		cand.Files = merged
	}
	if req.Playback != nil {
		/* Настоящий merge: Playback — четыре числа, и присланный нуль означает
		   «поле не задано», а не «поставь ноль». Раньше объект заменялся целиком:
		   панель, приславшая только linkBudgetPercent, обнуляла playTimeoutSec и
		   hlsCacheSegments, и HLS-прокси ждал сегменты 0 секунд. */
		merged := cfg.Playback
		if req.Playback.LinkBudgetPercent != 0 {
			merged.LinkBudgetPercent = req.Playback.LinkBudgetPercent
		}
		if req.Playback.PlayTimeoutSec > 0 {
			merged.PlayTimeoutSec = req.Playback.PlayTimeoutSec
		}
		if req.Playback.HLSCacheSegments > 0 {
			merged.HLSCacheSegments = req.Playback.HLSCacheSegments
		}
		merged.SegmentSec = 4 // поддерживается только 4 с (см. конфиг)
		cand.Playback = merged
	}
	if req.Log != nil {
		merged := cfg.Log
		if req.Log.Level != "" {
			merged.Level = req.Log.Level
		}
		if req.Log.Dir != "" {
			merged.Dir = req.Log.Dir
		}
		if req.Log.KeepDays > 0 {
			merged.KeepDays = req.Log.KeepDays
		}
		merged.ConnectionsLog = req.Log.ConnectionsLog
		cand.Log = merged
	}
	if err := cand.Validate(); err != nil {
		s.writeError(w, r, errBadRequest("%s", err.Error()))
		return
	}

	// Снимок для отката.
	oldFiles, oldPlayback, oldLog := cfg.Files, cfg.Playback, cfg.Log
	oldBitrate := s.d.TV.Video.MaxBitrateMbps

	/* Изменение полей и запись — один шаг: конфиг параллельно пишет ещё и
	   фоновый колбэк токена паринга ТВ (cmd/orc). */
	cfg.Begin()
	defer cfg.End()

	cfg.Files, cfg.Playback, cfg.Log = cand.Files, cand.Playback, cand.Log
	s.applyConfigLive()

	if err := cfg.SaveLocked(cfg.Path); err != nil {
		cfg.Files, cfg.Playback, cfg.Log = oldFiles, oldPlayback, oldLog
		s.d.TV.Video.MaxBitrateMbps = oldBitrate
		s.applyConfigLive()
		if s.d.Log != nil {
			s.d.Log.Error("не удалось записать конфиг — изменения отменены", "err", err.Error())
		}
		s.writeError(w, r, errInternal(err))
		return
	}
	if s.d.Log != nil {
		s.d.Log.Info("конфиг обновлён через API",
			"files.roots", cfg.Files.Roots, "budgetMbps", s.d.TV.Video.MaxBitrateMbps)
	}
	writeJSON(w, http.StatusOK, s.maskedConfig())
}

// applyConfigLive переносит изменённый конфиг в подсистемы, которые держат копию.
func (s *Server) applyConfigLive() {
	cfg := s.d.Cfg
	if s.d.Files != nil {
		s.d.Files.SetRoots(cfg.Files.Roots, cfg.Files.ExcludeGlobs, cfg.Files.Extensions)
	}
	s.d.TV.Video.MaxBitrateMbps = config.TVProfileBudget(s.d.TV.MaxLinkMbps, cfg.Playback.LinkBudgetPercent)
	/* Resolver держит свою копию профиля: без этого новый бюджет канала
	   применялся к решениям о direct/remux/transcode только после перезапуска
	   orc, хотя панель уже показывала новое значение (ревью 25.10.2026, раунд 9). */
	if s.d.Resolver != nil {
		s.d.Resolver.SetProfile(s.d.TV)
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
