package api

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"orc/internal/config"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/jobs"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/torrent"
)

// handleFiles — GET /api/v1/files?path=...&sort=name|date|size
func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	if s.d.Files == nil {
		s.writeError(w, r, errInternal(errors.New("раздатчик файлов не инициализирован")))
		return
	}
	path := r.URL.Query().Get("path")
	sortBy := r.URL.Query().Get("sort")
	entries, err := s.d.Files.List(path, sortBy)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]fileEntryDTO, 0, len(entries))
	for _, e := range entries {
		out = append(out, fileEntryDTO{
			Type: e.Type, Name: e.Name, Path: e.Path, ID: e.ID, Size: e.Size, MTime: e.MTime, Media: e.Media,
		})
	}
	writeJSON(w, http.StatusOK, FilesResponse{Path: path, Roots: s.d.Files.Roots(), Entries: out})
}

// handleFileByID — GET /api/v1/file/{id} на порту :8002 (Range-раздача для режима direct).
func (s *Server) handleFileByID(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		s.writeError(w, r, errBadRequest("не указан идентификатор файла"))
		return
	}
	// Торрент-источник: файла на диске может ещё не быть (или не быть вовсе) —
	// стрим проксируем из TorrServer /play, который качает по мере чтения.
	if s.d.Store != nil && s.d.Torrent != nil {
		if src, err := s.d.Store.Media.Source(r.Context(), id); err == nil && src.Type == "torrent" {
			s.serveTorrentFile(w, r, src)
			return
		}
	}
	if s.d.Files == nil {
		s.writeError(w, r, errInternal(errors.New("раздатчик файлов не инициализирован")))
		return
	}
	if err := s.d.Files.ServeBySourceID(w, r, id); err != nil {
		// Заголовки уже могли уйти (Range-ответ начался) — тогда просто пишем в лог.
		if errors.Is(err, fsmedia.ErrOutsideRoots) || w.Header().Get("Content-Type") == "" {
			s.writeError(w, r, err)
		} else if s.d.Log != nil {
			s.d.Log.Warn("раздача файла прервалась", "id", id, "err", err.Error())
		}
	}
}

// serveTorrentFile проксирует прямую отдачу файла раздачи из TorrServer
// (/play/<hash>/<id>): пробрасывает Range туда и Content-Range/Length/Type
// обратно, тело копирует потоком без буферизации. ТВ при этом по-прежнему
// ходит только на наши адреса, а мотор качает куски по мере чтения.
func (s *Server) serveTorrentFile(w http.ResponseWriter, r *http.Request, src store.MediaSource) {
	started := time.Now()
	cfg := s.d.Cfg.Snapshot()
	connectionsLog := cfg != nil && cfg.Log.ConnectionsLog
	if s.d.Log != nil && connectionsLog {
		s.d.Log.Info("запрос Range к торрент-файлу",
			"sourceId", src.ID, "hash", src.TorrentHash, "fileId", src.FileIndex,
			"range", r.Header.Get("Range"), "client", remoteHost(r))
	}
	resp, err := s.d.Torrent.StreamFile(r.Context(), src.TorrentHash, src.FileIndex, r.Header)
	if err != nil {
		if s.d.Log != nil {
			s.d.Log.Warn("TorrServer не открыл поток торрента",
				"sourceId", src.ID, "hash", src.TorrentHash, "fileId", src.FileIndex,
				"range", r.Header.Get("Range"), "client", remoteHost(r), "err", err.Error())
		}
		s.writeError(w, r, err)
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	written, copyErr := io.Copy(w, resp.Body)
	if s.d.Log != nil {
		if connectionsLog {
			attrs := []any{
				"sourceId", src.ID, "hash", src.TorrentHash, "fileId", src.FileIndex,
				"range", r.Header.Get("Range"), "status", resp.StatusCode,
				"contentType", resp.Header.Get("Content-Type"),
				"contentRange", resp.Header.Get("Content-Range"),
				"acceptRanges", resp.Header.Get("Accept-Ranges"),
				"contentLength", resp.ContentLength, "bytesWritten", written,
				"ms", time.Since(started).Milliseconds(), "client", remoteHost(r),
			}
			if copyErr != nil {
				attrs = append(attrs, "err", copyErr.Error())
				s.d.Log.Info("передача Range-потока торрента оборвалась", attrs...)
			} else {
				s.d.Log.Info("передача Range-потока торрента завершена", attrs...)
			}
		} else if copyErr != nil {
			// Закрытие со стороны ТВ (seek/stop) обычно штатно; сохраняем прежний
			// тихий диагностический след, даже если подробный access-log выключен.
			s.d.Log.Debug("стрим торрента оборвался", "sourceId", src.ID,
				"hash", src.TorrentHash, "fileId", src.FileIndex, "err", copyErr.Error())
		}
	}
}

// handleScanStart — POST /api/v1/library/scan {roots, mode} → {jobId}.
//
// Реализация полноценного сканера — Sprint 4; здесь уже настоящая фоновая задача,
// которая считает файлы в корнях и обновляет прогресс (клиент видит прогрессбар).
func (s *Server) handleScanStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Roots []string `json:"roots"`
		Mode  string   `json:"mode"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Jobs == nil {
		s.writeError(w, r, errInternal(errNoJobs))
		return
	}
	roots := req.Roots
	if len(roots) == 0 && s.d.Files != nil {
		roots = s.d.Files.Roots()
	}
	for _, root := range roots {
		if s.d.Files != nil && !s.d.Files.Allowed(root) {
			s.writeError(w, r, errBadRequest("корень %q вне разрешённых (config.files.roots)", root))
			return
		}
	}
	mode := req.Mode
	if mode == "" {
		mode = "incremental"
	}
	files := s.d.Files
	jobID := s.d.Jobs.Submit("library_scan", func(ctx context.Context, rep jobs.Reporter) (any, error) {
		if files == nil {
			return nil, errors.New("раздатчик файлов не инициализирован")
		}
		if len(roots) == 0 {
			// Раньше в этом случае задача «успешно» находила ноль файлов, и на ТВ
			// это выглядело как пустая «Главная» без причины (docs/10 §8).
			return nil, fsmedia.ErrNoRoots
		}
		// Скан пишет файлы в каталог: без этого у файла нет идентификатора,
		// /play его не находит, а «Продолжить»/«История» остаются пустыми.
		res, err := files.Scan(ctx, roots, mode, func(done, total int, msg string) {
			if total > 0 {
				rep.Progress(float64(done)/float64(total), msg)
			}
		})
		if err != nil {
			return nil, err
		}
		// Точные метаданные (ffprobe) и сопоставление с TMDB — Sprint 4;
		// сейчас задача честно сообщает, что нашла и записала.
		return map[string]any{
			"files": res.Files, "dirs": res.Dirs, "skipped": res.Skipped,
			"unchanged": res.Unchanged, "items": res.Items, "sources": res.Sources,
			"missing": res.Missing,
			"roots":   res.Roots, "warnings": res.Warnings, "mode": mode,
		}, nil
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"jobId": jobID})
}

// handleTorrentsList — GET /api/v1/torrents
func (s *Server) handleTorrentsList(w http.ResponseWriter, r *http.Request) {
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	list, err := s.d.Torrent.List(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// Ответ — массив раздач, как в docs/08 §4 (итоговые скорости клиент считает сам).
	out := make([]TorrentDTO, 0, len(list))
	for _, t := range list {
		out = append(out, TorrentDTO{
			Hash: t.Hash, Title: t.Title, State: t.State, Progress: t.Progress,
			DownBPS: t.DownBPS, UpBPS: t.UpBPS, Seeds: t.Seeds, Peers: t.Peers,
			Stat: t.Stat, InDB: t.InDB, Files: t.Files,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleTorrentsAdd — POST /api/v1/torrents {magnet} (страница добавления с ПК/телефона).
func (s *Server) handleTorrentsAdd(w http.ResponseWriter, r *http.Request) {
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	var req AddTorrentRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if !strings.HasPrefix(req.Magnet, "magnet:") {
		s.writeError(w, r, errBadRequest("ожидается поле magnet с magnet-ссылкой"))
		return
	}
	info, err := s.d.Torrent.Add(r.Context(), req.Magnet, req.Title, req.SaveToDB)
	if err != nil && !errors.Is(err, torrent.ErrNotReady) {
		s.writeError(w, r, err)
		return
	}
	if s.d.Store != nil {
		_ = s.d.Store.Torrents.Upsert(r.Context(), store.Torrent{
			Hash: info.Hash, Magnet: req.Magnet, Title: info.Title, AddedAt: time.Now().UTC(),
			LastSeen: time.Now().UTC(), State: info.State, Progress: info.Progress,
			DownBPS: info.DownBPS, Seeds: info.Seeds, Peers: info.Peers,
		})
	}
	// «Поставил на загрузку» значит «качай»: без читателя/preload мотор
	// куски не тянет, и фильм вечно висел с нулями (полевой разбор 25.10.2026).
	s.startPreloadFor(r.Context(), info)
	status := http.StatusCreated
	if errors.Is(err, torrent.ErrNotReady) {
		status = http.StatusAccepted // метаданные ещё собираются — клиент опросит статус
	}
	writeJSON(w, status, AddTorrentResponse{
		Hash: info.Hash, Title: info.Title, State: info.State, Progress: info.Progress,
		Files: len(info.Files), Ready: len(info.Files) > 0,
	})
}

// startPreloadFor запускает фоновый прогрев самого крупного файла раздачи
// (выбор файла — внутри torrent.Client.Preload). Файлов может ещё не быть
// (magnet с медленными метаданными, ответ 202): клиент сам дождётся их в
// фоне, поэтому здесь по отсутствию файлов не отказываем — иначе прогрев
// терялся навсегда и раздача оставалась с нулями (контрольное ревью 25.10).
func (s *Server) startPreloadFor(ctx context.Context, info torrent.Info) {
	if s.d.Torrent == nil || info.Hash == "" {
		return
	}
	if err := s.d.Torrent.Preload(ctx, info.Hash, 0, 60); err != nil && s.d.Log != nil {
		s.d.Log.Debug("автопрогрев после добавления не удался", "hash", info.Hash, "err", err.Error())
	}
}

// handleTorrentGet — GET /api/v1/torrents/{hash}
func (s *Server) handleTorrentGet(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	info, err := s.d.Torrent.Get(r.Context(), hash)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, TorrentDTO{
		Hash: info.Hash, Title: info.Title, State: info.State, Progress: info.Progress,
		DownBPS: info.DownBPS, UpBPS: info.UpBPS, Seeds: info.Seeds, Peers: info.Peers,
		Stat: info.Stat, InDB: info.InDB, Files: info.Files,
	})
}

// handleTorrentPreload — POST /api/v1/torrents/{hash}/preload
func (s *Server) handleTorrentPreload(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	var req PreloadRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	if err := s.d.Torrent.Preload(r.Context(), hash, req.FileID, req.Seconds); err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"hash": hash, "fileId": req.FileID, "preloading": true})
}

// handleTorrentDelete — DELETE /api/v1/torrents/{hash}?dropCache=true
func (s *Server) handleTorrentDelete(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	drop := r.URL.Query().Get("dropCache") == "true"
	if err := s.d.Torrent.Remove(r.Context(), hash, drop); err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Store != nil {
		_ = s.d.Store.Torrents.Delete(r.Context(), hash)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePlay — POST /api/v1/play: главный эндпоинт воспроизведения (docs/08 §5).
func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	var req PlayRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	req.ForceMode = strings.ToLower(strings.TrimSpace(req.ForceMode))
	switch req.ForceMode {
	case "", playback.ModeRemux, playback.ModeTranscode:
	default:
		s.writeError(w, r, errBadRequest("forceMode: допустимы только remux или transcode"))
		return
	}
	req.Quality = strings.ToLower(strings.TrimSpace(req.Quality))
	switch req.Quality {
	case "", playback.QualityAuto, playback.QualityUp1080, playback.QualityUp4K, playback.QualitySave:
	default:
		s.writeError(w, r, errBadRequest("quality: допустимы только auto, up1080, up4k или save"))
		return
	}
	if req.Source.FileID < 0 {
		s.writeError(w, r, errBadRequest("source.fileId не может быть отрицательным"))
		return
	}
	if s.d.Resolver == nil || s.d.Registry == nil || s.d.HLS == nil {
		s.writeError(w, r, errNotImplemented("воспроизведение (Sprint 2)"))
		return
	}
	if req.ForceMode != "" {
		s.d.Resolver.LiftSource(sourceFromRequest(req), req.ForceMode)
	}
	ctx := r.Context()
	host := hostOf(r)

	switch req.Source.Type {
	case "torrent":
		if s.d.Torrent == nil {
			s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
				Message: "торрент-мотор не сконфигурирован"})
			return
		}
		info, err := s.d.Torrent.Get(ctx, strings.ToLower(req.Source.Hash))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		if len(info.Files) == 0 {
			s.writeError(w, r, torrent.ErrNotReady)
			return
		}
		plan, err := s.d.Resolver.PlanTorrent(ctx, info, req.Source.FileID, sourceFromRequest(req))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		if s.d.Log != nil {
			s.d.Log.Info("план воспроизведения торрента",
				"client", remoteHost(r), "hash", info.Hash, "fileId", plan.FileID,
				"mode", plan.Mode, "reason", plan.Reason,
				"videoCodec", plan.VCodec, "audioCodec", plan.ACodec, "audioIdx", plan.AudioIdx,
				"durationSec", plan.Duration,
				"torrentProgress", info.Progress, "downBps", info.DownBPS,
				"seeds", info.Seeds, "peers", info.Peers)
		}
		// Заводим раздачу в каталоге: без media_item_id история и «Продолжить»
		// отбрасывали торрент-сессии, и экран выглядел пустым (docs/06 §4).
		mediaID, sourceID := s.registerTorrentSource(ctx, info, plan.FileID)
		torrSrc := s.torrentFFmpegSource(info.Hash, plan.FileID, req.AudioTrack, plan.Duration, req.StartPositionSec)
		subTracks := s.prepareTorrentSubtitles(ctx, sourceID, info.Hash, plan.FileID, plan.FileSize, plan.Subtitles, torrSrc, req.SubsTrack)
		session := s.d.Registry.New(playback.Session{
			Mode: plan.Mode, SourceType: "torrent", Hash: info.Hash, FileID: plan.FileID,
			MediaID: mediaID, SourceID: sourceID,
			StartSec: req.StartPositionSec, PositionSec: req.StartPositionSec,
			AudioIdx: req.AudioTrack, SubsLang: req.SubsTrack,
			MaxHeight: plan.MaxHeight, MaxBitrateKbps: plan.MaxBitrateKbps, HDRToSDR: plan.HDRToSDR,
			SubTracks: subTracks,
		})
		subsDTO := s.subtitleDTOs(host, session.ID, subTracks)
		// Греем начало файла в моторе (preload уходит в фон внутри клиента):
		// без читателя поднятая раздача куски не тянет, и старт упирался в
		// холодный кэш (docs/06 §7). Ошибка прогрева просмотр не отменяет —
		// /play и GST читают файл сами, просто старт будет медленнее.
		if perr := s.d.Torrent.Preload(ctx, info.Hash, plan.FileID, 60); perr != nil && s.d.Log != nil {
			s.d.Log.Debug("preload перед просмотром не удался", "hash", info.Hash, "err", perr.Error())
		}
		if plan.Mode == playback.ModeDirect && sourceID != "" {
			// Прямая отдача, как у файлов: ТВ читает /api/v1/file/<sourceId>
			// на :8002, orc проксирует Range-запросы в /play TorrServer,
			// который качает куски по мере чтения — фильм смотрится, пока
			// качается, и GST для этого не нужен. Раньше торренты ВСЕГДА
			// уходили в HLS/GST, а HLS.Start падал на /gst heartbeat
			// штатного мотора — просмотр не стартовал вовсе (полевой
			// разбор 25.10.2026).
			// Поля сессии меняются только через Registry.Update: session здесь — снимок,
			// и прямое присваивание ушло бы в никуда (а на живой записи дало бы гонку).
			cfg := s.d.Cfg.Snapshot()
			filesPort := 0
			if cfg != nil {
				filesPort = cfg.HTTP.FilesPort
			}
			session = s.markPlaying(session, streamURLFile(host, filesPort, sourceID, hls.AuthQuery(s.d.Cfg)))
			s.logPlaybackSession(r, session, plan, sourceID)
			s.persistPlaybackStart(r, session, plan, sourceID)
			writeJSON(w, http.StatusOK, PlayResponse{
				Session: session.ID, Mode: plan.Mode, FileID: plan.FileID, Stream: session.StreamURL,
				DurationSec: plan.Duration, StartPositionSec: plan.StartSec, Reason: plan.Reason,
				Audio: []TrackDTO{{Idx: plan.AudioIdx, Codec: plan.ACodec, Chosen: true}},
				Subs:  subsDTO,
			})
			return
		}
		session = s.markPlaying(session, s.d.HLS.BaseURL(host, session.ID)+"master.m3u8"+hls.AuthQuery(s.d.Cfg))
		if err := s.d.HLS.Start(ctx, session, torrSrc); err != nil {
			s.d.Registry.Remove(session.ID)
			s.writeError(w, r, err)
			return
		}
		baseOffsetSec := 0.0
		if torrSrc.InputURL != "" && req.StartPositionSec > 0 {
			baseOffsetSec = req.StartPositionSec
		}
		s.logPlaybackSession(r, session, plan, sourceID)
		s.persistPlaybackStart(r, session, plan, sourceID)
		writeJSON(w, http.StatusOK, PlayResponse{
			Session: session.ID, Mode: plan.Mode, FileID: plan.FileID, Stream: session.StreamURL,
			DurationSec: plan.Duration, StartPositionSec: plan.StartSec, BaseOffsetSec: baseOffsetSec,
			Reason: plan.Reason,
			Audio:  []TrackDTO{{Idx: plan.AudioIdx, Codec: plan.ACodec, Chosen: true}},
			Subs:   subsDTO,
		})
	case "file":
		src, err := s.d.Store.Media.Source(ctx, req.Source.ID)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		// Актуальные roots проверяются ДО планирования и запуска: путь из БД мог
		// остаться с прошлой конфигурации, и тогда direct/remux/transcode читали
		// файл вне разрешённых папок (ревью 2026-10-29, C03). Allowed раскрывает
		// symlink/junction, поэтому ссылка внутри корня наружу тоже отклоняется.
		if s.d.Files != nil && !s.d.Files.Allowed(src.Path) {
			s.writeError(w, r, fsmedia.ErrOutsideRoots)
			return
		}
		duration := 0.0
		var item store.MediaItem
		hasItem := false
		if loaded, ierr := s.d.Store.Media.Item(ctx, src.MediaItemID); ierr == nil {
			item = loaded
			hasItem = true
			duration = float64(item.DurationSec)
		}
		srcReq := sourceFromRequest(req)
		probedSubs, didProbe := s.enrichLocalFileIfNeeded(ctx, &src, &item, hasItem, &duration, &srcReq)
		plan, err := s.d.Resolver.PlanFile(ctx, src, duration, srcReq)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		if plan.Duration > 0 {
			duration = plan.Duration
		}
		if s.d.Log != nil {
			s.d.Log.Info("план воспроизведения файла",
				"client", remoteHost(r), "sourceId", src.ID, "mode", plan.Mode,
				"reason", plan.Reason, "container", src.Container,
				"videoCodec", plan.VCodec, "audioCodec", plan.ACodec, "audioIdx", plan.AudioIdx,
				"bitrateKbps", src.BitrateKbps, "durationSec", duration)
		}
		subTracks := s.prepareFileSubtitles(ctx, src, probedSubs, didProbe, req.SubsTrack)
		session := s.d.Registry.New(playback.Session{
			Mode: plan.Mode, SourceType: "file", MediaID: src.MediaItemID, SourceID: src.ID,
			StartSec: req.StartPositionSec, PositionSec: req.StartPositionSec,
			AudioIdx: req.AudioTrack, SubsLang: req.SubsTrack,
			MaxHeight: plan.MaxHeight, MaxBitrateKbps: plan.MaxBitrateKbps, HDRToSDR: plan.HDRToSDR,
			SubTracks: subTracks,
		})
		subsDTO := s.subtitleDTOs(host, session.ID, subTracks)
		if plan.Mode == playback.ModeDirect {
			// Прямая отдача файла: Range-сервер на :8002 — минимальная задержка старта.
			cfg := s.d.Cfg.Snapshot()
			filesPort := 0
			if cfg != nil {
				filesPort = cfg.HTTP.FilesPort
			}
			session = s.markPlaying(session, streamURLFile(host, filesPort, src.ID, hls.AuthQuery(s.d.Cfg)))
			s.logPlaybackSession(r, session, plan, src.ID)
			s.persistPlaybackStart(r, session, plan, src.ID)
			writeJSON(w, http.StatusOK, PlayResponse{
				Session: session.ID, Mode: plan.Mode, Stream: session.StreamURL,
				DurationSec: duration, StartPositionSec: plan.StartSec, Reason: plan.Reason,
				Subs: subsDTO,
			})
			return
		}
		session = s.markPlaying(session, s.d.HLS.BaseURL(host, session.ID)+"master.m3u8"+hls.AuthQuery(s.d.Cfg))
		if err := s.d.HLS.Start(ctx, session, hls.LocalSource{
			Path: src.Path, AudioIdx: req.AudioTrack, DurationSec: duration, StartSec: req.StartPositionSec,
		}); err != nil {
			s.d.Registry.Remove(session.ID)
			s.writeError(w, r, err)
			return
		}
		s.logPlaybackSession(r, session, plan, src.ID)
		s.persistPlaybackStart(r, session, plan, src.ID)
		baseOffsetSec := 0.0
		if req.StartPositionSec > 0 {
			baseOffsetSec = req.StartPositionSec
		}
		writeJSON(w, http.StatusOK, PlayResponse{
			Session: session.ID, Mode: plan.Mode, Stream: session.StreamURL,
			DurationSec: duration, StartPositionSec: plan.StartSec, BaseOffsetSec: baseOffsetSec,
			Reason: plan.Reason,
			Subs:   subsDTO,
		})
	case "online":
		if s.isKillSwitchTripped() {
			s.writeError(w, r, errKillSwitchBlocked())
			return
		}
		tabID := strings.TrimSpace(req.Source.BrowserID)
		rawURL := strings.TrimSpace(req.Source.URL)
		openedHere := false
		if tabID == "" {
			if rawURL == "" {
				s.writeError(w, r, errBadRequest("для source.type=online укажите url или browserId"))
				return
			}
			opened, oerr := s.browser.Open(ctx, rawURL)
			if oerr != nil {
				s.writeError(w, r, oerr)
				return
			}
			tabID = opened.ID
			openedHere = true
		} else if !validBrowserID(tabID) {
			s.writeError(w, r, errBadRequest("некорректный идентификатор вкладки %q", tabID))
			return
		}

		sniffSec := 20
		if cfg := s.d.Cfg.Snapshot(); cfg != nil && cfg.Browser.SniffTimeoutSec > 0 {
			sniffSec = cfg.Browser.SniffTimeoutSec
		}
		snap, cand, werr := s.browser.WaitStream(ctx, tabID, time.Duration(sniffSec)*time.Second)
		if werr != nil {
			if openedHere {
				_ = s.browser.Close(context.Background(), tabID)
			}
			s.writeError(w, r, werr)
			return
		}

		srcReq := sourceFromRequest(req)
		if srcReq.URL == "" {
			srcReq.URL = snap.URL
		}
		plan, perr := s.d.Resolver.PlanOnline(ctx, cand.Kind, cand.Width, cand.Height, cand.Bandwidth/1000, snap.DurationSec, srcReq)
		if perr != nil {
			s.writeError(w, r, perr)
			return
		}
		mediaID, sourceID := s.registerOnlineSource(ctx, snap, cand)
		session := s.d.Registry.New(playback.Session{
			Mode:           plan.Mode,
			SourceType:     "online",
			MediaID:        mediaID,
			SourceID:       sourceID,
			OnlineURL:      snap.URL,
			StartSec:       req.StartPositionSec,
			PositionSec:    req.StartPositionSec,
			AudioIdx:       req.AudioTrack,
			SubsLang:       req.SubsTrack,
			MaxHeight:      plan.MaxHeight,
			MaxBitrateKbps: plan.MaxBitrateKbps,
			HDRToSDR:       plan.HDRToSDR,
		})
		session = s.markPlaying(session, s.d.HLS.BaseURL(host, session.ID)+"master.m3u8"+hls.AuthQuery(s.d.Cfg))
		if err := s.d.HLS.Start(ctx, session, hls.LocalSource{
			InputURL:     cand.URL,
			InputHeaders: cand.InputHeaders(),
			AudioIdx:     req.AudioTrack,
			DurationSec:  plan.Duration,
			StartSec:     req.StartPositionSec,
		}); err != nil {
			s.d.Registry.Remove(session.ID)
			s.writeError(w, r, err)
			return
		}
		s.logPlaybackSession(r, session, plan, sourceID)
		s.persistPlaybackStart(r, session, plan, sourceID)
		baseOffsetSec := 0.0
		if req.StartPositionSec > 0 {
			baseOffsetSec = req.StartPositionSec
		}
		writeJSON(w, http.StatusOK, PlayResponse{
			Session: session.ID, Mode: plan.Mode, Stream: session.StreamURL,
			DurationSec: plan.Duration, StartPositionSec: plan.StartSec, BaseOffsetSec: baseOffsetSec,
			Reason: plan.Reason,
			Audio:  []TrackDTO{{Idx: plan.AudioIdx, Codec: plan.ACodec, Chosen: true}},
		})
	default:
		s.writeError(w, r, errBadRequest("source.type должен быть torrent, file или online"))
	}
}

func (s *Server) logPlaybackSession(r *http.Request, session *playback.Session, plan playback.Plan, sourceID string) {
	if s.d.Log == nil {
		return
	}
	attrs := []any{
		"session", session.ID, "sourceType", session.SourceType, "sourceId", sourceID,
		"mode", plan.Mode, "reason", plan.Reason, "durationSec", plan.Duration,
		"audioIdx", session.AudioIdx, "subsLang", session.SubsLang,
		"client", remoteHost(r),
	}
	if session.SourceType == "torrent" {
		attrs = append(attrs, "hash", session.Hash, "fileId", session.FileID)
	}
	s.d.Log.Info("сессия воспроизведения запущена", attrs...)
}

func (s *Server) persistPlaybackStart(r *http.Request, session *playback.Session, plan playback.Plan, sourceID string) {
	if s.d.Store == nil {
		return
	}
	mediaID := session.MediaID
	if err := s.d.Store.Playback.Start(r.Context(), store.Playback{
		MediaItemID: mediaID, MediaSourceID: sourceID, Session: session.ID, Mode: plan.Mode,
		StartedAt: time.Now().UTC(), PositionSec: plan.StartSec, DurationSec: plan.Duration,
	}); err != nil && s.d.Log != nil {
		s.d.Log.Warn("не удалось записать начало сессии", "session", session.ID, "err", err.Error())
	}
}

// markPlaying фиксирует адрес потока и состояние «играет» через Registry.Update и
// возвращает снимок сессии. Прямое присваивание полей здесь запрещено: Registry отдаёт
// копии (см. Registry.New/Get/Update), иначе получается гонка данных с читателями.
func (s *Server) markPlaying(session *playback.Session, streamURL string) *playback.Session {
	if session == nil {
		return nil
	}
	if s.d.Registry != nil {
		if updated, ok := s.d.Registry.Update(session.ID, func(x *playback.Session) {
			x.StreamURL = streamURL
			x.State = "playing"
		}); ok {
			return updated
		}
	}
	cp := *session
	cp.StreamURL, cp.State = streamURL, "playing"
	return &cp
}

// handleHLSFile — GET /api/v1/hls/{session}/{file} на порту :8001.
func (s *Server) handleHLSFile(w http.ResponseWriter, r *http.Request) {
	if s.d.HLS == nil || s.d.Registry == nil {
		s.writeError(w, r, errNotImplemented("HLS (Sprint 2)"))
		return
	}
	sessionID := r.PathValue("session")
	if !playback.ValidSessionID(sessionID) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор сессии"))
		return
	}
	file := r.PathValue("file")
	session, ok := s.d.Registry.Get(sessionID)
	if !ok {
		s.writeError(w, r, errNotFound("сессия "+sessionID))
		return
	}
	if file == "master.m3u8" {
		body, err := s.d.HLS.MasterPlaylist(r.Context(), session)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		// Плейлисты не кэшируем вообще: иначе ТВ застрянет на старом списке сегментов.
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	// Сегменты отдаём потоково через дескриптор файла (ServeContent), а под-плейлисты — с лимитом 2 МБ.
	if err := s.d.HLS.ServeFile(r.Context(), w, r, session, file, r.URL.RawQuery); err != nil {
		s.writeError(w, r, err)
	}
}

// handleProgress — POST /api/v1/progress (батч, можно пачкой за оффлайн-период).
func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	var req ProgressRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if len(req.Items) > 500 {
		s.writeError(w, r, errBadRequest("слишком большой батч: %d (максимум 500)", len(req.Items)))
		return
	}
	saved := 0
	for _, it := range req.Items {
		if it.Session == "" {
			continue
		}
		if s.d.Registry != nil {
			s.d.Registry.Update(it.Session, func(sess *playback.Session) {
				if it.PositionSec > 0 {
					sess.PositionSec = it.PositionSec
				}
				if it.State != "" {
					sess.State = it.State
				}
			})
		}
		if s.d.Store != nil {
			if err := s.d.Store.Playback.SaveProgress(r.Context(), it.Session, it.PositionSec, it.DurationSec); err != nil {
				if s.d.Log != nil {
					s.d.Log.Warn("не удалось сохранить прогресс", "session", it.Session, "err", err.Error())
				}
				continue
			}
			saved++
		}
	}
	writeJSON(w, http.StatusOK, ProgressResponse{Saved: saved})
}

// handleHeartbeat — POST /api/v1/play/{session}/heartbeat
func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("session")
	if !playback.ValidSessionID(sessionID) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор сессии"))
		return
	}
	var req HeartbeatRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Registry == nil {
		s.writeError(w, r, errNotFound("сессия "+sessionID))
		return
	}
	droppedDelta := 0.0
	session, ok := s.d.Registry.Update(sessionID, func(sess *playback.Session) {
		if req.PositionSec > 0 {
			sess.PositionSec = req.PositionSec
		}
		sess.BufferedSec = req.BufferedSec
		droppedDelta = float64(req.DroppedFrames - sess.Dropped)
		sess.Dropped = req.DroppedFrames
		if req.State != "" {
			sess.State = req.State
		}
		/* Generation — сколько heartbeat ПОДРЯД сообщают о нехватке буфера.
		   Без сброса счётчик копился за весь просмотр, и достаточно было трёх
		   случайных «буферизаций» за два часа, чтобы получить транскод 4K-файла
		   (ревью 25.10.2026, раунд 9). */
		if playback.StarvingSignal(req.BufferedSec, sess.State) {
			sess.Generation++
		} else {
			sess.Generation = 0
		}
	})
	if !ok {
		s.writeError(w, r, errNotFound("сессия "+sessionID))
		return
	}
	decision := playback.DecideHeartbeat(session, req.BufferedSec, droppedDelta)
	if decision.Action == "switch_mode" {
		/* Запоминаем поднятый режим для источника: иначе следующий POST /play
		   снова выберет direct по тем же характеристикам файла, и клиент будет
		   перестраивать поток по кругу. */
		if s.d.Resolver != nil {
			s.d.Resolver.Lift(playback.SourceKey(session), decision.Mode)
		}
	}
	if decision.Action == "stop" {
		// Клиент уже остановился — закрываем сессию и освобождаем ресурсы.
		if s.d.HLS != nil {
			s.d.HLS.Stop(sessionID)
		}
		/* Сессию закрывает сам сервер, поэтому и запись в БД закрываем здесь:
		   иначе «История» навсегда показывала её незавершённой, а /stop от
		   клиента мог уже не прийти (ревью 25.10.2026, раунд 9). */
		if s.d.Store != nil {
			if err := s.d.Store.Playback.Finish(r.Context(), sessionID, session.PositionSec, session.Dropped); err != nil && s.d.Log != nil {
				s.d.Log.Warn("не удалось закрыть сессию в БД (heartbeat stop)", "session", sessionID, "err", err.Error())
			}
		}
		s.d.Registry.Remove(sessionID)
	}
	if s.d.Torrent != nil && session.Hash != "" {
		// Продлеваем жизнь GStreamer-сессии TorrServer, иначе он её закроет и поток оборвётся.
		_ = s.d.Torrent.Heartbeat(r.Context(), session.Hash)
	}
	writeJSON(w, http.StatusOK, HeartbeatResponse{Action: decision.Action, Mode: decision.Mode, Reason: decision.Reason})
}

// handlePlayStop — POST /api/v1/play/{session}/stop
func (s *Server) handlePlayStop(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("session")
	// Идентификатор приходит из URL и уходит в HLS.Stop → os.RemoveAll(cache/<id>).
	// Без проверки формата "../../data" (через %2F) удалял каталог данных orc.
	if !playback.ValidSessionID(sessionID) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор сессии"))
		return
	}
	var req StopRequest
	if r.ContentLength > 0 {
		if err := decodeBody(w, r, &req); err != nil {
			s.writeError(w, r, err)
			return
		}
	}
	if s.d.HLS != nil {
		s.d.HLS.Stop(sessionID)
	}
	if s.d.Registry != nil {
		dropped := 0
		if session, ok := s.d.Registry.Get(sessionID); ok {
			dropped = session.Dropped
		}
		if s.d.Store != nil {
			if err := s.d.Store.Playback.Finish(r.Context(), sessionID, req.PositionSec, dropped); err != nil && s.d.Log != nil {
				s.d.Log.Warn("не удалось закрыть сессию в БД", "session", sessionID, "err", err.Error())
			}
		}
		s.d.Registry.Remove(sessionID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePlayError — POST /api/v1/play/{session}/error
func (s *Server) handlePlayError(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("session")
	if !playback.ValidSessionID(sessionID) {
		s.writeError(w, r, errBadRequest("некорректный идентификатор сессии"))
		return
	}
	var req PlayerErrorRequest
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if s.d.Log != nil {
		// Ошибки плеера — самое ценное для разбора проблем на ТВ, пишем всегда.
		attrs := []any{"session", sessionID, "code", req.Code, "msg", safeDiagnosticText(req.Message), "client", remoteHost(r)}
		if details := safeDiagnosticJSON(req.Details); details != "" && details != "{}" {
			attrs = append(attrs, "details", details)
		}
		s.d.Log.Warn("ошибка плеера на ТВ", attrs...)
	}
	if s.d.Store != nil {
		if err := s.d.Store.Playback.AddError(r.Context(), sessionID, req.Code, safeDiagnosticText(req.Message)); err != nil && s.d.Log != nil {
			s.d.Log.Warn("не удалось записать ошибку плеера", "session", sessionID, "err", err.Error())
		}
	}
	if s.d.Registry != nil && s.d.Resolver != nil {
		if session, ok := s.d.Registry.Get(sessionID); ok {
			code := strings.ToUpper(strings.TrimSpace(req.Code))
			nextMode := ""
			switch {
			case code == "NO_VIDEO_TRACK" || code == "VIDEO_DECODE_FAILED":
				// Ремукс (-c:v copy) не чинит неподдерживаемый видеокодек/профиль — сразу транскод.
				nextMode = playback.ModeTranscode
			case session.Mode == playback.ModeDirect:
				nextMode = playback.ModeRemux
			case session.Mode == playback.ModeRemux:
				nextMode = playback.ModeTranscode
			}
			if nextMode != "" {
				s.d.Resolver.Lift(playback.SourceKey(session), nextMode)
			}
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

// torrentFFmpegSource строит вход ffmpeg поверх HTTP-потока TorrServer (/play/<hash>/<id>),
// чтобы торренты в remux/transcode работали на штатном TorrServer без GStreamer.
func (s *Server) torrentFFmpegSource(hash string, fileID int, audioIdx int, durationSec, startSec float64) hls.LocalSource {
	if hash == "" || fileID <= 0 {
		return hls.LocalSource{}
	}
	cfg := s.d.Cfg.Snapshot()
	baseURL := ""
	if bp, ok := s.d.Torrent.(interface{ Base() string }); ok {
		baseURL = strings.TrimRight(bp.Base(), "/")
	}
	if baseURL == "" {
		addr := "127.0.0.1:8090"
		if cfg != nil && cfg.TorrServer.Addr != "" {
			addr = cfg.TorrServer.Addr
		}
		baseURL = "http://" + addr
	}
	var headers []string
	if cfg != nil && (cfg.TorrServer.User != "" || cfg.TorrServer.Pass != "") {
		cred := base64.StdEncoding.EncodeToString([]byte(cfg.TorrServer.User + ":" + cfg.TorrServer.Pass))
		headers = append(headers, "Authorization: Basic "+cred)
	}
	return hls.LocalSource{
		InputURL:     baseURL + "/play/" + url.PathEscape(hash) + "/" + itoa(fileID),
		InputHeaders: headers,
		AudioIdx:     audioIdx,
		DurationSec:  durationSec,
		StartSec:     startSec,
	}
}

// webUI отдаёт веб-морду (:8000) — статику из web/ (вшивается в бинарник через embed).
func (s *Server) webUI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.writeError(w, r, errNotFound("эндпоинт "+r.URL.Path))
			return
		}
		s.serveWebAsset(w, r)
	})
}

func streamURLFile(host string, port int, sourceID string, authQuery string) string {
	return "http://" + host + ":" + itoa(port) + "/api/v1/file/" + sourceID + authQuery
}

func sourceFromRequest(req PlayRequest) playback.Source {
	return playback.Source{
		Type: req.Source.Type, Hash: req.Source.Hash, FileID: req.Source.FileID, MediaID: req.Source.ID,
		URL: req.Source.URL, BrowserID: req.Source.BrowserID,
		AudioIdx: req.AudioTrack, SubsLang: req.SubsTrack, StartSec: req.StartPositionSec,
		ForceMode: req.ForceMode, Quality: req.Quality,
	}
}

// enrichLocalFileIfNeeded лениво запускает ffprobe (<= 3 с) при первом /play локального файла,
// если быстрый скан не заполнил видеокодек или длительность (#16), и кэширует результат в SQLite.
func (s *Server) enrichLocalFileIfNeeded(
	ctx context.Context,
	src *store.MediaSource,
	item *store.MediaItem,
	hasItem bool,
	duration *float64,
	srcReq *playback.Source,
) ([]torrent.SubtitleStreamInfo, bool) {
	if src == nil || src.Path == "" || (src.VCodec != "" && *duration > 0) {
		return nil, false
	}
	probeBin := resolveFFprobeBinary(s.d.Cfg.Snapshot())
	if probeBin == "" {
		return nil, false
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(
		pctx, probeBin,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		src.Path,
	).Output()
	if err != nil || len(out) == 0 {
		return nil, false
	}
	fi, ok := torrent.ParseFFprobeJSON(out)
	if !ok {
		return nil, false
	}
	if srcReq != nil {
		srcReq.VProfile = fi.Profile
		srcReq.PixFmt = fi.PixFmt
		srcReq.VLevel = fi.Level
		srcReq.VCodecTag = fi.CodecTag
		srcReq.DVProfile = fi.DVProfile
		srcReq.DVBLSignalCompatID = fi.DVBLSignalCompatID
	}
	sourceUpdated := false
	if fi.VCodec != "" && src.VCodec == "" {
		src.VCodec = fi.VCodec
		sourceUpdated = true
	}
	if fi.ACodec != "" && src.ACodec == "" {
		src.ACodec = fi.ACodec
		sourceUpdated = true
	}
	if fi.Width > 0 && src.Width == 0 {
		src.Width = fi.Width
		sourceUpdated = true
	}
	if fi.Height > 0 && src.Height == 0 {
		src.Height = fi.Height
		sourceUpdated = true
	}
	if fi.BitrateKbps > 0 && src.BitrateKbps == 0 {
		src.BitrateKbps = fi.BitrateKbps
		sourceUpdated = true
	}
	if fi.HDR != "" && src.HDR == "" {
		src.HDR = fi.HDR
		sourceUpdated = true
	}
	if sourceUpdated && s.d.Store != nil {
		_ = s.d.Store.Media.AddSource(ctx, *src)
	}
	if fi.DurationSec > 0 && *duration <= 0 {
		*duration = float64(fi.DurationSec)
		if hasItem && item != nil && item.DurationSec == 0 && s.d.Store != nil {
			item.DurationSec = fi.DurationSec
			_ = s.d.Store.Media.UpsertItem(ctx, *item)
		}
	}
	return fi.Subtitles, true
}

func resolveFFprobeBinary(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.FFmpeg.Path) != "" {
		ffPath := cfg.Resolve(cfg.FFmpeg.Path)
		dir := filepath.Dir(ffPath)
		ext := filepath.Ext(ffPath)
		candidates := []string{"ffprobe", "ffprobe.exe"}
		if ext != "" && ext != ".exe" {
			candidates = append([]string{"ffprobe" + ext}, candidates...)
		} else if ext == ".exe" {
			candidates = []string{"ffprobe.exe", "ffprobe"}
		}
		for _, name := range candidates {
			cand := filepath.Join(dir, name)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	if p, err := exec.LookPath("ffprobe"); err == nil {
		return p
	}
	return ""
}

// гарантируем, что интерфейсы не разойдутся: io.Reader нужен для multipart-загрузки .torrent
var _ = io.Discard
