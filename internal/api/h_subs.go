package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/subtitles"
	"orc/internal/torrent"
)

// handleSubsGet — GET /api/v1/subs/{session}/{lang} на порту :8001 (docs/08 §5, P-26).
// Поддерживает /ru, /ru.vtt, /ru.json и оконную выборку ?from=<sec>&to=<sec>,
// а для полного .vtt — стандартные Range-запросы (206 Partial Content).
func (s *Server) handleSubsGet(w http.ResponseWriter, r *http.Request) {
	if s.d.Registry == nil || s.subs == nil {
		s.writeError(w, r, errNotImplemented("субтитры (Sprint 2)"))
		return
	}
	sessionID := r.PathValue("session")
	if !playback.ValidSessionID(sessionID) {
		s.writeError(w, r, errNotFound("сессия "+sessionID))
		return
	}
	session, ok := s.d.Registry.Get(sessionID)
	if !ok {
		s.writeError(w, r, errNotFound("сессия "+sessionID))
		return
	}

	rawLang := strings.TrimSpace(r.PathValue("lang"))
	wantJSON, validExt := parseSubsFormatExt(rawLang)
	if !validExt {
		s.writeError(w, r, errNotFound("формат субтитров "+rawLang))
		return
	}
	tr, found := subtitles.MatchTrack(session.SubTracks, rawLang)
	if !found {
		s.writeError(w, r, errNotFound("дорожка субтитров "+rawLang))
		return
	}

	if !isRemoteMediaPath(tr.Path) && s.d.Files != nil && !s.d.Files.Allowed(tr.Path) {
		s.writeError(w, r, fsmedia.ErrOutsideRoots)
		return
	}

	hasWindow, fromSec, toSec, qerr := parseSubsWindowQuery(r)
	if qerr != nil {
		s.writeError(w, r, qerr)
		return
	}

	if wantJSON {
		_, cues, err := s.subs.ReadCues(r.Context(), tr)
		if err != nil {
			s.writeSubsError(w, r, err)
			return
		}
		if hasWindow {
			cues = subtitles.FilterWindow(cues, fromSec, toSec)
		}
		if cues == nil {
			cues = []subtitles.Cue{}
		}
		writeJSON(w, http.StatusOK, cues)
		return
	}

	if hasWindow {
		_, cues, err := s.subs.ReadCues(r.Context(), tr)
		if err != nil {
			s.writeSubsError(w, r, err)
			return
		}
		filtered := subtitles.FilterWindow(cues, fromSec, toSec)
		body := subtitles.RenderVTT(filtered)
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		http.ServeContent(w, r, tr.Lang+".vtt", time.Time{}, strings.NewReader(body))
		return
	}

	vttPath, err := s.subs.Materialize(r.Context(), tr)
	if err != nil {
		s.writeSubsError(w, r, err)
		return
	}
	f, err := os.Open(vttPath)
	if err != nil {
		s.writeSubsError(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		s.writeSubsError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	http.ServeContent(w, r, tr.Lang+".vtt", fi.ModTime(), f)
}

func (s *Server) writeSubsError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, subtitles.ErrSymlink):
		s.writeError(w, r, fsmedia.ErrOutsideRoots)
	case errors.Is(err, os.ErrNotExist):
		s.writeError(w, r, errNotFound("файл субтитров не найден"))
	default:
		s.writeError(w, r, err)
	}
}

func parseSubsFormatExt(rawLang string) (wantJSON bool, ok bool) {
	s := strings.TrimSpace(rawLang)
	if s == "" || strings.ContainsAny(s, `/\`) || strings.Contains(s, "..") {
		return false, false
	}
	low := strings.ToLower(s)
	switch {
	case strings.HasSuffix(low, ".json"):
		stem := strings.TrimSuffix(low, ".json")
		return true, stem != ""
	case strings.HasSuffix(low, ".vtt"):
		stem := strings.TrimSuffix(low, ".vtt")
		return false, stem != ""
	case strings.Contains(low, "."):
		// Любое постороннее расширение (.srt, .ass, .xml) в URL не поддерживается:
		// наружу эндпоинт отдаёт только WebVTT или JSON.
		return false, false
	default:
		return false, true
	}
}

func parseSubsWindowQuery(r *http.Request) (hasWindow bool, fromSec, toSec float64, err error) {
	q := r.URL.Query()
	rawFrom := strings.TrimSpace(q.Get("from"))
	rawTo := strings.TrimSpace(q.Get("to"))
	if rawFrom == "" && rawTo == "" {
		return false, 0, 0, nil
	}
	fromSec = 0
	toSec = 1e12
	if rawFrom != "" {
		v, perr := strconv.ParseFloat(rawFrom, 64)
		if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return false, 0, 0, errBadRequest("некорректный параметр from")
		}
		fromSec = v
	}
	if rawTo != "" {
		v, perr := strconv.ParseFloat(rawTo, 64)
		if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < fromSec {
			return false, 0, 0, errBadRequest("некорректный параметр to")
		}
		toSec = v
	}
	return true, fromSec, toSec, nil
}

func isRemoteMediaPath(p string) bool {
	low := strings.ToLower(strings.TrimSpace(p))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

// prepareTorrentSubtitles собирает встроенные текстовые дорожки торрент-файла для сессии.
func (s *Server) prepareTorrentSubtitles(
	ctx context.Context,
	sourceID string,
	hash string,
	fileID int,
	fileSize int64,
	probed []torrent.SubtitleStreamInfo,
	torrSrc hls.LocalSource,
	preferredLang string,
) []subtitles.Track {
	if len(probed) == 0 || torrSrc.InputURL == "" {
		return nil
	}
	raw := make([]subtitles.Track, 0, len(probed))
	for _, st := range probed {
		if !subtitles.IsTextSubtitleCodec(st.Codec) {
			continue
		}
		raw = append(raw, subtitles.Track{
			Lang:         st.Lang,
			Title:        st.Title,
			Format:       subtitles.CanonicalSubtitleFormat(st.Codec),
			Source:       "embedded",
			Path:         torrSrc.InputURL,
			StreamIndex:  st.StreamIndex,
			SourceHash:   hash,
			FileID:       fileID,
			FileSize:     fileSize,
			Forced:       st.Forced,
			Default:      st.Default,
			InputHeaders: append([]string(nil), torrSrc.InputHeaders...),
		})
	}
	finalized := subtitles.FinalizeTracks(raw, preferredLang)
	s.persistSubtitles(ctx, sourceID, finalized)
	return finalized
}

// prepareFileSubtitles объединяет внешние файлы рядом с видео, встроенные потоки контейнера
// и ранее сохранённые записи таблицы subtitle для локального источника.
func (s *Server) prepareFileSubtitles(
	ctx context.Context,
	src store.MediaSource,
	probed []torrent.SubtitleStreamInfo,
	didProbe bool,
	preferredLang string,
) []subtitles.Track {
	if s.subs == nil || src.Path == "" {
		return nil
	}
	var allowedFn func(string) bool
	if s.d.Files != nil {
		allowedFn = s.d.Files.Allowed
	}

	sidecars, _ := s.subs.DiscoverSidecars(src.Path, allowedFn)
	seenFilePaths := make(map[string]bool, len(sidecars))
	raw := make([]subtitles.Track, 0, len(sidecars)+len(probed)+2)
	for _, tr := range sidecars {
		seenFilePaths[tr.Path] = true
		raw = append(raw, tr)
	}

	var stored []store.Subtitle
	hasStoredEmbedded := false
	if s.d.Store != nil && src.ID != "" {
		stored, _ = s.d.Store.Subs.ForSource(ctx, src.ID)
		for _, sub := range stored {
			if sub.Source == "embedded" {
				hasStoredEmbedded = true
			}
		}
	}

	// Если enrichLocalFileIfNeeded пропустил ffprobe (видеокодек и длительность уже были в БД),
	// а встроенные субтитры для этого файла ещё не индексировались — проверяем потоки разово.
	if !didProbe && len(probed) == 0 && !hasStoredEmbedded {
		probed = s.probeLocalSubtitles(ctx, src.Path)
	}

	seenStreams := make(map[int]bool, len(probed))
	for _, st := range probed {
		if !subtitles.IsTextSubtitleCodec(st.Codec) {
			continue
		}
		seenStreams[st.StreamIndex] = true
		raw = append(raw, subtitles.Track{
			Lang:        st.Lang,
			Title:       st.Title,
			Format:      subtitles.CanonicalSubtitleFormat(st.Codec),
			Source:      "embedded",
			Path:        src.Path,
			StreamIndex: st.StreamIndex,
			Forced:      st.Forced,
			Default:     st.Default,
		})
	}

	for _, sub := range stored {
		switch sub.Source {
		case "file":
			if sub.Path == "" || seenFilePaths[sub.Path] {
				continue
			}
			if allowedFn != nil && !allowedFn(sub.Path) {
				continue
			}
			if fi, err := os.Lstat(sub.Path); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			seenFilePaths[sub.Path] = true
			fmtName := subtitles.CanonicalSubtitleFormat(sub.Format)
			if fmtName == "" {
				fmtName = "srt"
			}
			raw = append(raw, subtitles.Track{
				Lang:        sub.Lang,
				Title:       sub.Title,
				Format:      fmtName,
				Source:      "file",
				Path:        sub.Path,
				StreamIndex: -1,
				Default:     sub.IsDefault,
			})
		case "embedded":
			vidPath, idx, ok := parseEmbeddedSubPath(sub.Path, src.Path)
			if !ok || seenStreams[idx] {
				continue
			}
			if allowedFn != nil && !allowedFn(vidPath) {
				continue
			}
			seenStreams[idx] = true
			fmtName := subtitles.CanonicalSubtitleFormat(sub.Format)
			if fmtName == "" {
				fmtName = "srt"
			}
			raw = append(raw, subtitles.Track{
				Lang:        sub.Lang,
				Title:       sub.Title,
				Format:      fmtName,
				Source:      "embedded",
				Path:        vidPath,
				StreamIndex: idx,
				Default:     sub.IsDefault,
			})
		}
	}

	finalized := subtitles.FinalizeTracks(raw, preferredLang)
	s.persistSubtitles(ctx, src.ID, finalized)
	return finalized
}

func (s *Server) probeLocalSubtitles(ctx context.Context, videoPath string) []torrent.SubtitleStreamInfo {
	probeBin := resolveFFprobeBinary(s.d.Cfg.Snapshot())
	if probeBin == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(
		pctx, probeBin,
		"-v", "quiet",
		"-print_format", "json",
		"-show_streams",
		videoPath,
	).Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	fi, ok := torrent.ParseFFprobeJSON(out)
	if !ok {
		return nil
	}
	return fi.Subtitles
}

func (s *Server) persistSubtitles(ctx context.Context, sourceID string, tracks []subtitles.Track) {
	if s.d.Store == nil || sourceID == "" || len(tracks) == 0 {
		return
	}
	for _, tr := range tracks {
		recPath := tr.Path
		if tr.Source == "embedded" {
			recPath = tr.Path + "#stream=" + itoa(tr.StreamIndex)
		}
		sum := sha256.Sum256([]byte(sourceID + "|" + tr.Source + "|" + recPath))
		id := "sub_" + hex.EncodeToString(sum[:8])
		_ = s.d.Store.Subs.Upsert(ctx, store.Subtitle{
			ID:            id,
			MediaSourceID: sourceID,
			Lang:          tr.Lang,
			Title:         tr.Title,
			Source:        tr.Source,
			Format:        tr.Format,
			Path:          recPath,
			IsDefault:     tr.Default,
		})
	}
}

func parseEmbeddedSubPath(storedPath, fallbackVideoPath string) (string, int, bool) {
	const marker = "#stream="
	idxPos := strings.LastIndex(storedPath, marker)
	if idxPos < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(storedPath[idxPos+len(marker):])
	if err != nil || n < 0 {
		return "", 0, false
	}
	vid := storedPath[:idxPos]
	if vid == "" {
		vid = fallbackVideoPath
	}
	if vid == "" {
		return "", 0, false
	}
	return vid, n, true
}

func (s *Server) subtitleDTOs(host, sessionID string, tracks []subtitles.Track) []SubtitleDTO {
	if len(tracks) == 0 {
		return nil
	}
	cfg := s.d.Cfg.Snapshot()
	hlsPort := 8001
	if cfg != nil && cfg.HTTP.HLSPort > 0 {
		hlsPort = cfg.HTTP.HLSPort
	}
	authQ := hls.AuthQuery(s.d.Cfg)
	out := make([]SubtitleDTO, 0, len(tracks))
	for _, tr := range tracks {
		out = append(out, SubtitleDTO{
			Lang:    tr.Lang,
			Title:   tr.Title,
			URL:     "http://" + host + ":" + itoa(hlsPort) + "/api/v1/subs/" + sessionID + "/" + tr.Lang + ".vtt" + authQ,
			Default: tr.Default,
		})
	}
	return out
}
