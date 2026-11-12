package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/subtitles"
)

func TestSubsEndpointEndToEnd(t *testing.T) {
	st := rootsStore(t)
	base := t.TempDir()
	moviesDir := filepath.Join(base, "Movies")
	subsCacheDir := filepath.Join(base, "data", "subtitles")
	binDir := filepath.Join(base, "bin")
	for _, d := range []string{moviesDir, subsCacheDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	cfg.Files.Roots = []string{moviesDir}

	if runtime.GOOS != "windows" {
		fakeFFprobe := filepath.Join(binDir, "ffprobe")
		probeScript := "#!/bin/sh\n" +
			"cat <<'EOF'\n" +
			"{\"streams\":[{\"index\":0,\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":1920,\"height\":1080,\"disposition\":{\"default\":1}},{\"index\":2,\"codec_type\":\"subtitle\",\"codec_name\":\"subrip\",\"disposition\":{\"default\":1},\"tags\":{\"language\":\"rus\",\"title\":\"Dubbed\"}}],\"format\":{\"duration\":\"3600\"}}\n" +
			"EOF\n"
		if err := os.WriteFile(fakeFFprobe, []byte(probeScript), 0o755); err != nil {
			t.Fatal(err)
		}
		fakeFFmpeg := filepath.Join(binDir, "ffmpeg")
		extractScript := "#!/bin/sh\n" +
			"for last; do true; done\n" +
			"printf '1\\n00:00:15,000 --> 00:00:18,000\\nВстроенная дорожка\\n\\n' > \"$last\"\n"
		if err := os.WriteFile(fakeFFmpeg, []byte(extractScript), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg.FFmpeg.Path = fakeFFmpeg
	}

	moviePath := filepath.Join(moviesDir, "Solaris.mp4")
	if err := os.WriteFile(moviePath, []byte("mp4-body"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Внешний русский SRT в Windows-1251 с репликами в начале и на 11-й минуте.
	cp1251Word := []byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2} // "Привет"
	srtBytes := append([]byte("1\r\n00:00:02,000 --> 00:00:05,000\r\n"), cp1251Word...)
	srtBytes = append(srtBytes, []byte("\r\n\r\n2\r\n00:11:10,500 --> 00:11:15,000\r\nOK 670\r\n")...)
	if err := os.WriteFile(filepath.Join(moviesDir, "Solaris.ru.srt"), srtBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Внешний английский ASS с тегами позиционирования и векторным рисунком.
	assText := "[Events]\n" +
		"Format: Layer, Start, End, Style, Text\n" +
		"Dialogue: 0,0:00:03.00,0:00:06.00,Default,{\\an8}Hello\\N{\\i1}World{\\i0}\n" +
		"Dialogue: 0,0:00:07.00,0:00:09.00,Draw,{\\p1}m 0 0 l 10 10{\\p0}\n"
	if err := os.WriteFile(filepath.Join(moviesDir, "Solaris.eng.ass"), []byte(assText), 0o644); err != nil {
		t.Fatal(err)
	}

	stMovie, err := os.Stat(moviePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.Media.UpsertItem(ctx, store.MediaItem{
		ID: "m_sol", Kind: "movie", Title: "Solaris", DurationSec: 3600,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID: "f_sol", MediaItemID: "m_sol", Type: "file", Path: moviePath,
		Size: stMovie.Size(), MTime: stMovie.ModTime().UTC(),
		Container: "mp4", VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 8000,
	}); err != nil {
		t.Fatal(err)
	}

	tv := config.BuildTVProfile(cfg)
	reg := playback.NewRegistry(nil)
	res := playback.NewResolver(cfg, tv, nil, nil)
	files := fsmedia.New(cfg.Files, st, nil)
	hlsProxy := hls.New(cfg, nil, reg, nil, nil, filepath.Join(base, "data", "cache", "hls"))
	subsMgr := subtitles.NewManager(cfg, subsCacheDir, nil)

	srv := New(&Deps{
		Cfg: cfg, Store: st, Files: files, Registry: reg, Resolver: res, HLS: hlsProxy, Subs: subsMgr, TV: tv,
	})

	// 1. POST /api/v1/play должен вернуть список subs с внешними дорожками на :8001.
	playBody, _ := json.Marshal(PlayRequest{
		Source: PlaySource{Type: "file", ID: "f_sol"},
	})
	playReq := httptest.NewRequest(http.MethodPost, "/api/v1/play", bytes.NewReader(playBody))
	playReq.Host = "127.0.0.1:8000"
	playRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(playRec, playReq)
	if playRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/play status=%d body=%s", playRec.Code, playRec.Body.String())
	}
	var playResp PlayResponse
	if err := json.Unmarshal(playRec.Body.Bytes(), &playResp); err != nil {
		t.Fatalf("decode PlayResponse: %v", err)
	}
	if len(playResp.Subs) < 2 {
		t.Fatalf("expected at least 2 subtitle tracks in PlayResponse, got %+v", playResp.Subs)
	}
	var ruTrack *SubtitleDTO
	for i := range playResp.Subs {
		if playResp.Subs[i].Lang == "ru" {
			ruTrack = &playResp.Subs[i]
		}
	}
	if ruTrack == nil || !ruTrack.Default {
		t.Fatalf("expected external ru track to be default: %+v", playResp.Subs)
	}
	if !strings.Contains(ruTrack.URL, "127.0.0.1:8001/api/v1/subs/"+playResp.Session+"/ru.vtt") {
		t.Fatalf("unexpected subtitle URL: %s", ruTrack.URL)
	}

	// 2. GET /api/v1/subs/{session}/ru.vtt -> 200 text/vtt; charset=utf-8.
	getVTT := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/ru.vtt", nil)
	vttRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(vttRec, getVTT)
	if vttRec.Code != http.StatusOK {
		t.Fatalf("GET ru.vtt status=%d body=%s", vttRec.Code, vttRec.Body.String())
	}
	if ct := vttRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/vtt") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if !strings.Contains(vttRec.Body.String(), "Привет") || !strings.Contains(vttRec.Body.String(), "00:11:10.500 --> 00:11:15.000") {
		t.Fatalf("unexpected VTT body:\n%s", vttRec.Body.String())
	}

	// Без расширения (/ru и /rus) тоже отвечает 200 text/vtt.
	for _, alias := range []string{"ru", "rus"} {
		reqAlias := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/"+alias, nil)
		recAlias := httptest.NewRecorder()
		srv.handler.ServeHTTP(recAlias, reqAlias)
		if recAlias.Code != http.StatusOK {
			t.Fatalf("GET /%s status=%d", alias, recAlias.Code)
		}
	}

	// 3. Range-запрос к полному .vtt -> 206 Partial Content.
	rangeReq := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/ru.vtt", nil)
	rangeReq.Header.Set("Range", "bytes=0-5")
	rangeRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET status=%d, expected 206", rangeRec.Code)
	}
	if rangeRec.Body.String() != "WEBVTT" {
		t.Fatalf("Range body=%q, want WEBVTT", rangeRec.Body.String())
	}

	// 4. Оконная выборка ?from=600&to=1200 оставляет только вторую реплику (670.5 с).
	winReq := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/ru.vtt?from=600&to=1200", nil)
	winRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(winRec, winReq)
	if winRec.Code != http.StatusOK {
		t.Fatalf("windowed GET status=%d", winRec.Code)
	}
	if strings.Contains(winRec.Body.String(), "Привет") || !strings.Contains(winRec.Body.String(), "OK 670") {
		t.Fatalf("windowed VTT filtering failed:\n%s", winRec.Body.String())
	}

	// 5. Формат .json отдаёт массив {start, end, text}.
	jsonReq := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/en.json", nil)
	jsonRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(jsonRec, jsonReq)
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("GET en.json status=%d body=%s", jsonRec.Code, jsonRec.Body.String())
	}
	var cues []subtitles.Cue
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &cues); err != nil {
		t.Fatalf("decode en.json: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Hello\n<i>World</i>" {
		t.Fatalf("unexpected ASS->JSON cues: %+v", cues)
	}

	// 6. Несуществующая дорожка и несуществующая сессия -> 404 с кодом NOT_FOUND.
	for _, badPath := range []string{
		"/api/v1/subs/" + playResp.Session + "/ja.vtt",
		"/api/v1/subs/s_deadbeef/ru.vtt",
		"/api/v1/subs/not_a_session/ru.vtt",
	} {
		badReq := httptest.NewRequest(http.MethodGet, badPath, nil)
		badRec := httptest.NewRecorder()
		srv.handler.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, expected 404 (%s)", badPath, badRec.Code, badRec.Body.String())
		}
		if !strings.Contains(badRec.Body.String(), `"NOT_FOUND"`) {
			t.Fatalf("GET %s missing NOT_FOUND code: %s", badPath, badRec.Body.String())
		}
	}

	// Некорректное окно -> 400 BAD_REQUEST.
	badWinReq := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/ru.vtt?from=500&to=100", nil)
	badWinRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(badWinRec, badWinReq)
	if badWinRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on inverted window, got %d", badWinRec.Code)
	}

	// 7. Встроенная дорожка из ffprobe/ffmpeg получает код ru-2 и извлекается по запросу.
	if runtime.GOOS != "windows" {
		embReq := httptest.NewRequest(http.MethodGet, "/api/v1/subs/"+playResp.Session+"/ru-2.vtt", nil)
		embRec := httptest.NewRecorder()
		srv.handler.ServeHTTP(embRec, embReq)
		if embRec.Code != http.StatusOK {
			t.Fatalf("GET embedded ru-2.vtt status=%d body=%s", embRec.Code, embRec.Body.String())
		}
		if !strings.Contains(embRec.Body.String(), "Встроенная дорожка") {
			t.Fatalf("unexpected embedded VTT:\n%s", embRec.Body.String())
		}
	}
}
