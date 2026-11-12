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

type playOffsetEngine struct {
	torrent.Engine
	infos map[string]torrent.Info
}

func (e *playOffsetEngine) Get(_ context.Context, hash string) (torrent.Info, error) {
	info, ok := e.infos[hash]
	if !ok {
		return torrent.Info{}, torrent.ErrNotFound
	}
	return info, nil
}

func (e *playOffsetEngine) ProbeFile(_ context.Context, hash string, fileID int) (torrent.FileInfo, error) {
	info, ok := e.infos[hash]
	if !ok {
		return torrent.FileInfo{}, torrent.ErrNotFound
	}
	for _, f := range info.Files {
		if f.ID == fileID {
			return f, nil
		}
	}
	return torrent.FileInfo{}, torrent.ErrNotFound
}

func (e *playOffsetEngine) Preload(_ context.Context, _ string, _ int, _ int) error {
	return nil
}

func (e *playOffsetEngine) Heartbeat(_ context.Context, _ string) error {
	return nil
}

func writeFakeFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell-стаб ffmpeg не запускается на Windows")
	}
	bin := filepath.Join(dir, "fake-ffmpeg.sh")
	script := "#!/bin/sh\n" +
		"for last; do :; done\n" +
		"out_dir=$(dirname \"$last\")\n" +
		"printf 'ts' > \"$out_dir/seg-000000.ts\"\n" +
		"printf 'ts' > \"$out_dir/seg-000001.ts\"\n" +
		"printf '#EXTM3U\\n#EXT-X-ENDLIST\\n' > \"$last\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return bin
}

// baseOffsetSec в ответе POST /api/v1/play равен startPositionSec строго тогда,
// когда сервер сам сдвигает поток через ffmpeg -ss (file + remux/transcode при
// startPositionSec > 0). Для direct и для проксирования TorrServer /gst/ без -ss
// сервер обязан вернуть baseOffsetSec = 0, чтобы клиент сделал AVPlay.seekTo сам.
func TestPlayResponseBaseOffsetSec(t *testing.T) {
	st := rootsStore(t)
	base := t.TempDir()
	moviesDir := filepath.Join(base, "Movies")
	logDir := filepath.Join(base, "logs")
	cacheDir := filepath.Join(base, "data", "cache", "hls")
	for _, d := range []string{moviesDir, logDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	directPath := filepath.Join(moviesDir, "direct.mp4")
	transcodePath := filepath.Join(moviesDir, "transcode.mkv")
	for _, p := range []string{directPath, transcodePath} {
		if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stDirect, err := os.Stat(directPath)
	if err != nil {
		t.Fatal(err)
	}
	stTranscode, err := os.Stat(transcodePath)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	cfg.Files.Roots = []string{moviesDir}
	cfg.Log.Dir = logDir
	cfg.FFmpeg.Path = writeFakeFFmpeg(t, base)
	cfg.Playback.PlayTimeoutSec = 5

	ctx := context.Background()
	if err := st.Media.UpsertItem(ctx, store.MediaItem{ID: "m_dir", Kind: "movie", Title: "Direct", DurationSec: 3600}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID: "f_direct", MediaItemID: "m_dir", Type: "file", Path: directPath,
		Size: stDirect.Size(), MTime: stDirect.ModTime().UTC(),
		Container: "mp4", VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 5000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.UpsertItem(ctx, store.MediaItem{ID: "m_tr", Kind: "movie", Title: "Transcode", DurationSec: 3600}); err != nil {
		t.Fatal(err)
	}
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID: "f_transcode", MediaItemID: "m_tr", Type: "file", Path: transcodePath,
		Size: stTranscode.Size(), MTime: stTranscode.ModTime().UTC(),
		Container: "mkv", VCodec: "av1", ACodec: "dts", Width: 1920, Height: 1080, BitrateKbps: 8000,
	}); err != nil {
		t.Fatal(err)
	}

	eng := &playOffsetEngine{
		infos: map[string]torrent.Info{
			"aaaa1111": {
				Hash:  "aaaa1111",
				Title: "Direct Torrent",
				Files: []torrent.FileInfo{{
					ID: 1, Path: "movie.mp4", Size: 1024 * 1024,
					VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 5000, DurationSec: 3600,
				}},
			},
			"bbbb2222": {
				Hash:  "bbbb2222",
				Title: "Remux Torrent",
				Files: []torrent.FileInfo{{
					ID: 1, Path: "movie.mkv", Size: 1024 * 1024,
					VCodec: "hevc", ACodec: "dts", Width: 1920, Height: 1080, BitrateKbps: 8000, DurationSec: 3600,
				}},
			},
		},
	}

	files := fsmedia.New(cfg.Files, st, nil)
	reg := playback.NewRegistry(nil)
	sup := execx.New(nil)
	profile := config.DefaultTVProfile(cfg)
	hlsProxy := hls.New(cfg, eng, reg, sup, nil, cacheDir)
	t.Cleanup(func() {
		for _, s := range reg.List() {
			hlsProxy.Stop(s.ID)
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
		HLS:      hlsProxy,
	})

	doPlay := func(name string, payload map[string]any) PlayResponse {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/play", strings.NewReader(string(raw)))
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: код %d, ожидался 200 (тело: %s)", name, rec.Code, rec.Body.String())
		}
		var out PlayResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: decode PlayResponse: %v", name, err)
		}
		return out
	}

	gotFileDirect := doPlay("file+direct", map[string]any{
		"source":           map[string]any{"type": "file", "id": "f_direct"},
		"startPositionSec": 600,
	})
	if gotFileDirect.Mode != playback.ModeDirect || gotFileDirect.BaseOffsetSec != 0 {
		t.Fatalf("file+direct: mode=%q baseOffsetSec=%v, ожидалось direct и 0", gotFileDirect.Mode, gotFileDirect.BaseOffsetSec)
	}

	gotFileTranscode := doPlay("file+transcode@600", map[string]any{
		"source":           map[string]any{"type": "file", "id": "f_transcode"},
		"startPositionSec": 600,
	})
	if gotFileTranscode.Mode != playback.ModeTranscode || gotFileTranscode.BaseOffsetSec != 600 {
		t.Fatalf("file+transcode@600: mode=%q baseOffsetSec=%v, ожидалось transcode и 600", gotFileTranscode.Mode, gotFileTranscode.BaseOffsetSec)
	}

	gotFileTranscodeZero := doPlay("file+transcode@0", map[string]any{
		"source":           map[string]any{"type": "file", "id": "f_transcode"},
		"startPositionSec": 0,
	})
	if gotFileTranscodeZero.BaseOffsetSec != 0 {
		t.Fatalf("file+transcode@0: baseOffsetSec=%v, ожидалось 0", gotFileTranscodeZero.BaseOffsetSec)
	}

	gotTorrentDirect := doPlay("torrent+direct", map[string]any{
		"source":           map[string]any{"type": "torrent", "hash": "aaaa1111", "fileId": 1},
		"startPositionSec": 600,
	})
	if gotTorrentDirect.Mode != playback.ModeDirect || gotTorrentDirect.BaseOffsetSec != 0 {
		t.Fatalf("torrent+direct: mode=%q baseOffsetSec=%v, ожидалось direct и 0", gotTorrentDirect.Mode, gotTorrentDirect.BaseOffsetSec)
	}

	gotTorrentRemux := doPlay("torrent+remux(ffmpeg)", map[string]any{
		"source":           map[string]any{"type": "torrent", "hash": "bbbb2222", "fileId": 1},
		"startPositionSec": 600,
	})
	if gotTorrentRemux.Mode == playback.ModeDirect || gotTorrentRemux.BaseOffsetSec != 600 {
		t.Fatalf("torrent+ffmpeg: mode=%q baseOffsetSec=%v, ожидался не-direct и baseOffsetSec=600",
			gotTorrentRemux.Mode, gotTorrentRemux.BaseOffsetSec)
	}
}

func TestPlayForceModeAndErrorLift(t *testing.T) {
	st := rootsStore(t)
	base := t.TempDir()
	moviesDir := filepath.Join(base, "Movies")
	logDir := filepath.Join(base, "logs")
	cacheDir := filepath.Join(base, "data", "cache", "hls")
	for _, d := range []string{moviesDir, logDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	directPath := filepath.Join(moviesDir, "direct.mp4")
	directPath2 := filepath.Join(moviesDir, "direct2.mp4")
	for _, p := range []string{directPath, directPath2} {
		if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stInfo, err := os.Stat(directPath)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	cfg.Files.Roots = []string{moviesDir}
	cfg.Log.Dir = logDir
	cfg.FFmpeg.Path = writeFakeFFmpeg(t, base)
	cfg.FFmpeg.MaxConcurrent = 6
	cfg.Playback.PlayTimeoutSec = 5

	ctx := context.Background()
	for _, item := range []struct{ mID, sID, p string }{
		{"m_1", "f_1", directPath},
		{"m_2", "f_2", directPath2},
	} {
		if err := st.Media.UpsertItem(ctx, store.MediaItem{ID: item.mID, Kind: "movie", Title: item.mID, DurationSec: 1800}); err != nil {
			t.Fatal(err)
		}
		if err := st.Media.AddSource(ctx, store.MediaSource{
			ID: item.sID, MediaItemID: item.mID, Type: "file", Path: item.p,
			Size: stInfo.Size(), MTime: stInfo.ModTime().UTC(),
			Container: "mp4", VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 5000,
		}); err != nil {
			t.Fatal(err)
		}
	}

	eng := &playOffsetEngine{
		infos: map[string]torrent.Info{
			"cccc3333": {
				Hash:  "cccc3333",
				Title: "Torrent Force",
				Files: []torrent.FileInfo{{
					ID: 1, Path: "movie.mp4", Size: 1024 * 1024,
					VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 5000, DurationSec: 1800,
				}},
			},
		},
	}

	files := fsmedia.New(cfg.Files, st, nil)
	reg := playback.NewRegistry(nil)
	sup := execx.New(nil)
	profile := config.DefaultTVProfile(cfg)
	hlsProxy := hls.New(cfg, eng, reg, sup, nil, cacheDir)
	t.Cleanup(func() {
		for _, s := range reg.List() {
			hlsProxy.Stop(s.ID)
		}
	})

	srv := New(&Deps{
		Cfg: cfg, Store: st, Files: files, Torrent: eng,
		Registry: reg, TV: profile, Resolver: playback.NewResolver(cfg, profile, eng, nil), HLS: hlsProxy,
	})

	postJSON := func(path string, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Неизвестный forceMode отвергается 400.
	bad := postJSON("/api/v1/play", map[string]any{
		"source":    map[string]any{"type": "file", "id": "f_1"},
		"forceMode": "invalid",
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("некорректный forceMode дал %d, ожидался 400", bad.Code)
	}

	// 2. forceMode="remux" на торренте поднимает режим и запоминает Lift.
	recForce := postJSON("/api/v1/play", map[string]any{
		"source":    map[string]any{"type": "torrent", "hash": "cccc3333", "fileId": 1},
		"forceMode": "remux",
	})
	if recForce.Code != http.StatusOK {
		t.Fatalf("forceMode remux: %d (%s)", recForce.Code, recForce.Body.String())
	}
	var respForce PlayResponse
	_ = json.Unmarshal(recForce.Body.Bytes(), &respForce)
	if respForce.Mode != playback.ModeRemux {
		t.Fatalf("forceMode=remux вернул %q", respForce.Mode)
	}
	recNext := postJSON("/api/v1/play", map[string]any{
		"source": map[string]any{"type": "torrent", "hash": "cccc3333", "fileId": 1},
	})
	var respNext PlayResponse
	_ = json.Unmarshal(recNext.Body.Bytes(), &respNext)
	if respNext.Mode != playback.ModeRemux {
		t.Fatalf("повторный /play без forceMode откатился в %q вместо сохранённого remux", respNext.Mode)
	}

	// 3. Ошибка NO_VIDEO_TRACK сразу поднимает direct → transcode (минуя remux).
	recDir := postJSON("/api/v1/play", map[string]any{
		"source": map[string]any{"type": "file", "id": "f_1"},
	})
	var respDir PlayResponse
	_ = json.Unmarshal(recDir.Body.Bytes(), &respDir)
	if respDir.Mode != playback.ModeDirect {
		t.Fatalf("ожидался начальный direct, получено %q", respDir.Mode)
	}
	recErr := postJSON("/api/v1/play/"+respDir.Session+"/error", map[string]any{
		"code":    "NO_VIDEO_TRACK",
		"message": "звук без видео",
	})
	if recErr.Code != http.StatusAccepted {
		t.Fatalf("playError NO_VIDEO_TRACK: %d", recErr.Code)
	}
	recAfterNoVideo := postJSON("/api/v1/play", map[string]any{
		"source": map[string]any{"type": "file", "id": "f_1"},
	})
	var respAfterNoVideo PlayResponse
	_ = json.Unmarshal(recAfterNoVideo.Body.Bytes(), &respAfterNoVideo)
	if respAfterNoVideo.Mode != playback.ModeTranscode {
		t.Fatalf("после NO_VIDEO_TRACK ожидался transcode, получено %q", respAfterNoVideo.Mode)
	}

	// 4. Обычная ошибка плеера поднимает ступенчато: direct → remux → transcode.
	recStep0 := postJSON("/api/v1/play", map[string]any{"source": map[string]any{"type": "file", "id": "f_2"}})
	var s0 PlayResponse
	_ = json.Unmarshal(recStep0.Body.Bytes(), &s0)
	postJSON("/api/v1/play/"+s0.Session+"/error", map[string]any{"code": "PLAYER_PLAY_FAILED", "message": "err"})
	recStep1 := postJSON("/api/v1/play", map[string]any{"source": map[string]any{"type": "file", "id": "f_2"}})
	var s1 PlayResponse
	_ = json.Unmarshal(recStep1.Body.Bytes(), &s1)
	if s1.Mode != playback.ModeRemux {
		t.Fatalf("первая ошибка должна поднять direct → remux, получено %q", s1.Mode)
	}
	postJSON("/api/v1/play/"+s1.Session+"/error", map[string]any{"code": "PLAYER_PLAY_FAILED", "message": "err2"})
	recStep2 := postJSON("/api/v1/play", map[string]any{"source": map[string]any{"type": "file", "id": "f_2"}})
	var s2 PlayResponse
	_ = json.Unmarshal(recStep2.Body.Bytes(), &s2)
	if s2.Mode != playback.ModeTranscode {
		t.Fatalf("вторая ошибка должна поднять remux → transcode, получено %q", s2.Mode)
	}
}
