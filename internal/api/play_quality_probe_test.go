package api

import (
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
	"orc/internal/execx"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/torrent"
)

type addValidatingEngine struct {
	playOffsetEngine
}

func (e *addValidatingEngine) Add(_ context.Context, magnet, title string, _ bool) (torrent.Info, error) {
	if err := torrent.ValidateMagnet(magnet); err != nil {
		return torrent.Info{}, err
	}
	return torrent.Info{Hash: "0123456789abcdef0123456789abcdef01234567", Title: title}, nil
}

func TestPlayQualityValidationExplicitFileID404AndLazyFFprobe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell-стабы ffmpeg/ffprobe не запускаются на Windows")
	}
	st := rootsStore(t)
	base := t.TempDir()
	moviesDir := filepath.Join(base, "Movies")
	logDir := filepath.Join(base, "logs")
	cacheDir := filepath.Join(base, "data", "cache", "hls")
	binDir := filepath.Join(base, "bin")
	for _, d := range []string{moviesDir, logDir, cacheDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fakeFFmpeg := writeFakeFFmpeg(t, binDir)
	fakeFFprobe := filepath.Join(binDir, "ffprobe")
	probeScript := "#!/bin/sh\n" +
		"cat <<'EOF'\n" +
		"{\"streams\":[{\"codec_type\":\"video\",\"codec_name\":\"h264\",\"profile\":\"High\",\"pix_fmt\":\"yuv420p\",\"level\":41,\"width\":1920,\"height\":1080,\"disposition\":{\"default\":1}},{\"codec_type\":\"audio\",\"codec_name\":\"aac\",\"disposition\":{\"default\":1}}],\"format\":{\"duration\":\"5432.9\",\"bit_rate\":\"25000000\"}}\n" +
		"EOF\n"
	if err := os.WriteFile(fakeFFprobe, []byte(probeScript), 0o755); err != nil {
		t.Fatalf("write fake ffprobe: %v", err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	cfg.Files.Roots = []string{moviesDir}
	cfg.Log.Dir = logDir
	cfg.FFmpeg.Path = fakeFFmpeg
	cfg.FFmpeg.HWAccel = "none"
	cfg.FFmpeg.H264Encoder = "libx264"
	cfg.Playback.PlayTimeoutSec = 5

	moviePath := filepath.Join(moviesDir, "Unprobed.mp4")
	if err := os.WriteFile(moviePath, []byte("mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	stMovie, err := os.Stat(moviePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.Media.UpsertItem(ctx, store.MediaItem{
		ID: "m_unprobed", Kind: "movie", Title: "Unprobed", DurationSec: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID: "f_unprobed", MediaItemID: "m_unprobed", Type: "file", Path: moviePath,
		Size: stMovie.Size(), MTime: stMovie.ModTime().UTC(),
		Container: "mp4", // VCodec и DurationSec намеренно пустые, как после быстрого скана.
	}); err != nil {
		t.Fatal(err)
	}

	eng := &addValidatingEngine{
		playOffsetEngine: playOffsetEngine{
			infos: map[string]torrent.Info{
				"0123456789abcdef0123456789abcdef01234567": {
					Hash: "0123456789abcdef0123456789abcdef01234567",
					Files: []torrent.FileInfo{
						{ID: 1, Path: "Film.mp4", Size: 1000, VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 5000},
					},
				},
			},
		},
	}
	files := fsmedia.New(cfg.Files, st, nil)
	reg := playback.NewRegistry(nil)
	sup := execx.New(nil)
	profile := config.DefaultTVProfile(cfg)
	proxy := hls.New(cfg, eng, reg, sup, nil, cacheDir)
	t.Cleanup(func() {
		for _, s := range reg.List() {
			proxy.Stop(s.ID)
		}
	})
	srv := New(&Deps{
		Cfg:      cfg,
		Store:    st,
		Files:    files,
		Torrent:  eng,
		Registry: reg,
		TV:       profile,
		Resolver: playback.NewResolver(cfg, profile, eng, nil),
		HLS:      proxy,
	})

	// 1. Неизвестное значение quality → 400 BAD_REQUEST.
	recBadQ := httptest.NewRecorder()
	reqBadQ := httptest.NewRequest(http.MethodPost, "/api/v1/play",
		strings.NewReader(`{"source":{"type":"file","id":"f_unprobed"},"quality":"ultra8k"}`))
	srv.mux.ServeHTTP(recBadQ, reqBadQ)
	if recBadQ.Code != http.StatusBadRequest {
		t.Fatalf("невалидный quality: status=%d, ожидался 400", recBadQ.Code)
	}

	// 2. Явный несуществующий fileId=99 в раздаче → 404 NOT_FOUND (#21).
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodPost, "/api/v1/play",
		strings.NewReader(`{"source":{"type":"torrent","hash":"0123456789abcdef0123456789abcdef01234567","fileId":99}}`))
	srv.mux.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("несуществующий fileId=99: status=%d body=%s, ожидался 404", rec404.Code, rec404.Body.String())
	}

	// 3. Битая magnet-ссылка на POST /api/v1/torrents → 400 BAD_REQUEST (C23).
	recMag := httptest.NewRecorder()
	reqMag := httptest.NewRequest(http.MethodPost, "/api/v1/torrents",
		strings.NewReader(`{"magnet":"magnet:?xt=urn:btih:not-a-valid-hash"}`))
	srv.mux.ServeHTTP(recMag, reqMag)
	if recMag.Code != http.StatusBadRequest {
		t.Fatalf("битый btih: status=%d body=%s, ожидался 400", recMag.Code, recMag.Body.String())
	}

	// 4. Локальный файл с пустыми VCodec/DurationSec + quality="save" (25 Мбит > 20 Мбит):
	// ленивый ffprobe подтягивает 5432 с и 25 Мбит/с, кэширует в БД, а save включает transcode.
	recPlay := httptest.NewRecorder()
	reqPlay := httptest.NewRequest(http.MethodPost, "/api/v1/play",
		strings.NewReader(`{"source":{"type":"file","id":"f_unprobed"},"quality":"save"}`))
	srv.mux.ServeHTTP(recPlay, reqPlay)
	if recPlay.Code != http.StatusOK {
		t.Fatalf("POST /play (lazy ffprobe + save): status=%d body=%s", recPlay.Code, recPlay.Body.String())
	}
	var resp PlayResponse
	if err := json.Unmarshal(recPlay.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal PlayResponse: %v", err)
	}
	if resp.Mode != playback.ModeTranscode {
		t.Fatalf("mode = %q, ожидался transcode для 25 Мбит при quality=save", resp.Mode)
	}
	if resp.DurationSec != 5432 {
		t.Fatalf("durationSec = %v, ожидалось 5432 из ленивого ffprobe", resp.DurationSec)
	}
	proxy.Stop(resp.Session)

	cachedItem, err := st.Media.Item(ctx, "m_unprobed")
	if err != nil || cachedItem.DurationSec != 5432 {
		t.Fatalf("кэш media_item.duration_sec = %+v (err=%v), ожидалось 5432", cachedItem, err)
	}
	cachedSrc, err := st.Media.Source(ctx, "f_unprobed")
	if err != nil || cachedSrc.VCodec != "h264" || cachedSrc.BitrateKbps != 25000 {
		t.Fatalf("кэш media_source = %+v (err=%v), ожидались h264 и 25000 kbps", cachedSrc, err)
	}
}
