package hls

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/playback"
	"orc/internal/torrent"
)

func TestWaitSegmentsAcceptsCompletedSingleSegmentPlaylist(t *testing.T) {
	cacheDir := t.TempDir()
	sessionDir := filepath.Join(cacheDir, "short")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "seg-000000.ts"), []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	playlist := "#EXTM3U\n#EXTINF:1.0,\nseg-000000.ts\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(sessionDir, "master.m3u8"), []byte(playlist), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &Proxy{cacheDir: cacheDir}
	if err := p.waitSegments(context.Background(), "short", 2, time.Second); err != nil {
		t.Fatalf("completed one-segment playlist should be ready: %v", err)
	}
}

func TestWaitSegmentsDoesNotAcceptIncompleteSingleSegmentPlaylist(t *testing.T) {
	cacheDir := t.TempDir()
	sessionDir := filepath.Join(cacheDir, "warming")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "seg-000000.ts"), []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	playlist := "#EXTM3U\n#EXTINF:1.0,\nseg-000000.ts\n"
	if err := os.WriteFile(filepath.Join(sessionDir, "master.m3u8"), []byte(playlist), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &Proxy{cacheDir: cacheDir}
	err := p.waitSegments(context.Background(), "warming", 2, 10*time.Millisecond)
	if err != ErrSegmentNotReady {
		t.Fatalf("incomplete playlist should remain not-ready, got %v", err)
	}
}

// contentTypeFor решает, с каким типом отдаём сегмент ТВ. Не тот тип — и плеер
// откажется играть поток, хотя сегменты на месте.
func TestFFmpegArgsBoundHLSCache(t *testing.T) {
	cfg := config.Default()
	cfg.Playback.HLSCacheSegments = 7
	p := New(cfg, nil, nil, nil, nil, t.TempDir())
	args := p.ffmpegArgs(&playback.Session{Mode: playback.ModeRemux}, LocalSource{Path: "movie.mkv"}, t.TempDir())

	wantPairs := map[string]string{
		"-hls_list_size":        "7",
		"-hls_delete_threshold": "1",
		"-hls_flags":            "delete_segments+independent_segments",
	}
	for flag, value := range wantPairs {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("ffmpeg args missing %s %s: %v", flag, value, args)
		}
	}
	if containsArg(args, "-hls_playlist_type") {
		t.Errorf("bounded rolling playlist must not use event playlist: %v", args)
	}
	if !containsArg(args, "-re") || indexArg(args, "-re") > indexArg(args, "-i") {
		t.Errorf("ffmpeg input must be paced in real time to keep the rolling cache usable: %v", args)
	}
}

func containsArg(args []string, want string) bool { return indexArg(args, want) >= 0 }

func indexArg(args []string, want string) int {
	for i, arg := range args {
		if arg == want {
			return i
		}
	}
	return -1
}

func TestContentTypeFor(t *testing.T) {
	cases := []struct{ name, want string }{
		{"seg0.ts", "video/mp2t"},
		{"seg123.ts", "video/mp2t"},
		{"init.mp4", "video/mp4"},
		{"chunk1.m4s", "video/mp4"},
		{"subs.vtt", "text/vtt; charset=utf-8"},
		{"master.m3u8", "application/octet-stream"},
		{"unknown.bin", "application/octet-stream"},
		{"", "application/octet-stream"},
	}
	for _, c := range cases {
		if got := contentTypeFor(c.name); got != c.want {
			t.Errorf("contentTypeFor(%q) = %q, ожидалось %q", c.name, got, c.want)
		}
	}
}

// countSegments считает то, по чему ждут старта потока: сколько сегментов ffmpeg
// уже записал. Ошибка здесь — «ТВ показывает чёрный экран, хотя ffmpeg работает».
func TestCountSegments(t *testing.T) {
	dir := t.TempDir()
	if got := countSegments(dir); got != 0 {
		t.Fatalf("пустой каталог: countSegments = %d, ожидалось 0", got)
	}
	for _, name := range []string{"seg0.ts", "seg1.ts", "seg2.m4s", "init.mp4",
		"master.m3u8", "subs.vtt", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("не создать %s: %v", name, err)
		}
	}
	// Считаем только сегменты: .ts и .m4s. Плейлисты и субтитры — не сегменты.
	if got := countSegments(dir); got != 3 {
		t.Fatalf("countSegments = %d, ожидалось 3", got)
	}
}

func TestCountSegmentsMissingDir(t *testing.T) {
	// Несуществующий каталог — не повод падать: это нормальное состояние,
	// пока ffmpeg не создал первый сегмент.
	if got := countSegments(filepath.Join(t.TempDir(), "no-such-dir")); got != 0 {
		t.Fatalf("countSegments(несуществующий) = %d, ожидалось 0", got)
	}
}

type rawFetchEngine struct {
	torrent.Engine
	path string
	body []byte
}

func (e *rawFetchEngine) FetchRaw(_ context.Context, path string) ([]byte, error) {
	e.path = path
	if e.body != nil {
		return e.body, nil
	}
	return []byte("#EXTM3U\nvideo.m3u8\n"), nil
}

func TestMasterPlaylistPassesTorrentFileID(t *testing.T) {
	engine := &rawFetchEngine{}
	p := &Proxy{engine: engine}
	s := &playback.Session{SourceType: "torrent", Hash: "abc123", FileID: 7}
	if _, err := p.MasterPlaylist(context.Background(), s); err != nil {
		t.Fatalf("MasterPlaylist: %v", err)
	}
	if want := "/gst/abc123/master.m3u8?index=7"; engine.path != want {
		t.Fatalf("GST master path = %q, ожидалось %q", engine.path, want)
	}
}

func TestFileSupportsNestedGSTPathAndQuery(t *testing.T) {
	engine := &rawFetchEngine{body: []byte("segment")}
	p := &Proxy{engine: engine}
	s := &playback.Session{ID: "s1", SourceType: "torrent", Hash: "abc123"}
	body, contentType, err := p.File(context.Background(), s, "seg/000001.m4s?audio=2")
	if err != nil {
		t.Fatalf("File nested URI: %v", err)
	}
	if string(body) != "segment" || contentType != "video/mp4" {
		t.Fatalf("unexpected body/content type: %q %q", body, contentType)
	}
	if want := "/gst/abc123/seg/000001.m4s?audio=2"; engine.path != want {
		t.Fatalf("upstream path = %q, want %q", engine.path, want)
	}
}

func TestFileRejectsTraversal(t *testing.T) {
	p := &Proxy{}
	s := &playback.Session{SourceType: "torrent", Hash: "abc123"}
	for _, name := range []string{"../secret", "seg/../../secret", "/etc/passwd", `seg\\secret`} {
		if _, _, err := p.File(context.Background(), s, name); err == nil {
			t.Errorf("File(%q) accepted unsafe path", name)
		}
	}
}

func TestLocalCacheMethodsRejectTraversalSessionID(t *testing.T) {
	p := &Proxy{cacheDir: t.TempDir()}
	s := &playback.Session{ID: "../outside", SourceType: "file"}
	if _, err := p.MasterPlaylist(context.Background(), s); err == nil {
		t.Fatal("MasterPlaylist accepted a session id that escapes cacheDir")
	}
	if _, _, err := p.File(context.Background(), s, "seg-000001.ts"); err == nil {
		t.Fatal("File accepted a session id that escapes cacheDir")
	}
	if err := p.Start(context.Background(), s, LocalSource{Path: "movie.mkv"}); err == nil {
		t.Fatal("Start accepted a session id that escapes cacheDir")
	}
}

func TestRewritePlaylistKeepsNestedPathsAndDoesNotLeakToken(t *testing.T) {
	p := proxyWithToken("secret-token")
	s := &playback.Session{ID: "s1", SourceType: "torrent", Hash: "abc123"}
	input := []byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://example.invalid/key\"\nseg/1.m4s?audio=2\n")
	got := string(p.rewritePlaylist(context.Background(), input, s, ""))
	if strings.Contains(got, "example.invalid/key?token=") || strings.Contains(got, "example.invalid/key&token=") {
		t.Fatalf("orc token leaked to foreign URI: %s", got)
	}
	if !strings.Contains(got, `URI="https://example.invalid/key"`) {
		t.Fatalf("foreign URI unexpectedly changed: %s", got)
	}
	if !strings.Contains(got, "seg/1.m4s?audio=2&token=secret-token") {
		t.Fatalf("nested path/query not preserved: %s", got)
	}
}

func TestTorrentMasterPlaylistNameRequiresFileID(t *testing.T) {
	for _, id := range []int{0, -1} {
		if _, err := torrentMasterPlaylistName(id); err == nil {
			t.Errorf("torrentMasterPlaylistName(%d) обязан отклонять невыбранный файл", id)
		}
	}
}

// TestAuthQuery — токен для AVPlay: пусто при выключенной авторизации, ?token=…
// при включённой, с экранированием (ревью 10 от 25.10.2026: без токена в URL
// плеер получал 401 и показывал чёрный экран).
func TestAuthQuery(t *testing.T) {
	if got := AuthQuery(nil); got != "" {
		t.Fatalf("AuthQuery(nil) = %q, ожидалось пусто", got)
	}
	cfg := &config.Config{}
	cfg.Auth.Disabled = true
	if got := AuthQuery(cfg); got != "" {
		t.Fatalf("при auth.disabled токен не нужен, получено %q", got)
	}
	cfg.Auth.Disabled = false
	cfg.Auth.Token = "abc123"
	if got := AuthQuery(cfg); got != "?token=abc123" {
		t.Fatalf("AuthQuery = %q, ожидалось ?token=abc123", got)
	}
}

// TestWithAuthKeepsQuery — ссылка из плейлиста может уже иметь query (TorrServer
// отдаёт ?id=123): токен обязан дописываться через &, а не затирать параметр.
// proxyWithToken — прокси с включённой авторизацией и заданным токеном.
// Токен больше не хранится в прокси, поэтому берём его из конфига.
func proxyWithToken(tok string) *Proxy {
	cfg := &config.Config{}
	cfg.Auth.Token = tok
	return &Proxy{cfg: cfg}
}

func TestWithAuthKeepsQuery(t *testing.T) {
	p := proxyWithToken("abc")
	if got := p.withAuth("seg-1.ts"); got != "seg-1.ts?token=abc" {
		t.Fatalf("без query = %q", got)
	}
	if got := p.withAuth("video.m3u8?id=7"); got != "video.m3u8?id=7&token=abc" {
		t.Fatalf("с query = %q", got)
	}
	off := &Proxy{}
	if got := off.withAuth("seg-1.ts"); got != "seg-1.ts" {
		t.Fatalf("без авторизации ссылку менять нельзя, получено %q", got)
	}
}

// TestWithAuthAttrs — токен должен попадать и в URI-атрибуты тегов плейлиста:
// fMP4 живёт в #EXT-X-MAP:URI="init.mp4", и без токена AVPlay получал на нём 401.
func TestWithAuthAttrs(t *testing.T) {
	p := proxyWithToken("abc")
	cases := []struct{ in, want string }{
		{`#EXT-X-MAP:URI="init.mp4",BYTERANGE="100@0"`, `#EXT-X-MAP:URI="init.mp4?token=abc",BYTERANGE="100@0"`},
		{`#EXT-X-KEY:METHOD=AES-128,URI="key.bin"`, `#EXT-X-KEY:METHOD=AES-128,URI="key.bin?token=abc"`},
		{`#EXT-X-MEDIA:TYPE=AUDIO,URI="audio.m3u8"`, `#EXT-X-MEDIA:TYPE=AUDIO,URI="audio.m3u8?token=abc"`},
		{`#EXTINF:4.0,`, `#EXTINF:4.0,`},
		{`#EXT-X-VERSION:3`, `#EXT-X-VERSION:3`},
	}
	for _, c := range cases {
		if got := p.withAuthAttrs(c.in); got != c.want {
			t.Fatalf("withAuthAttrs(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
	if got := (&Proxy{}).withAuthAttrs(`#EXT-X-MAP:URI="init.mp4"`); got != `#EXT-X-MAP:URI="init.mp4"` {
		t.Fatalf("без авторизации строку менять нельзя, получено %q", got)
	}
}

// TestAuthQueryEscapesToken — токен со спецсимволами обязан экранироваться, иначе
// подписанный URL развалится на стороне AVPlay (там уже нечего чинить заголовком).
func TestAuthQueryEscapesToken(t *testing.T) {
	empty := &config.Config{}
	if got := AuthQuery(empty); got != "" {
		t.Fatalf("без токена ожидалась пустая строка, получено %q", got)
	}
	on := &config.Config{}
	on.Auth.Token = "ab+c/d"
	if got := AuthQuery(on); got != "?token=ab%2Bc%2Fd" {
		t.Fatalf("AuthQuery = %q, ожидалось экранирование спецсимволов", got)
	}
}

// TestWithAuthFollowsTokenRotation — токен читается на каждый запрос: после смены
// токена в веб-морде (POST /api/v1/auth/token/rotate) плейлист обязан отдавать
// новый токен, иначе ТВ получал 401 на сегменты (чёрный экран) до перезапуска orc.
func TestWithAuthFollowsTokenRotation(t *testing.T) {
	cfg := &config.Config{}
	cfg.Auth.Token = "old"
	p := &Proxy{cfg: cfg}
	if got := p.withAuth("seg1.ts"); got != "seg1.ts?token=old" {
		t.Fatalf("до смены токена: %q", got)
	}
	cfg.Auth.Token = "new"
	if got := p.withAuth("seg1.ts"); got != "seg1.ts?token=new" {
		t.Fatalf("после смены токена: %q, ожидалось seg1.ts?token=new", got)
	}
	if got := p.withAuthAttrs(`#EXT-X-MAP:URI="init.mp4"`); got != `#EXT-X-MAP:URI="init.mp4?token=new"` {
		t.Fatalf("URI-атрибут после смены токена: %q", got)
	}
}
