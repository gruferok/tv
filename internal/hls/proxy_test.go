package hls

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/playback"
	"orc/internal/torrent"
)

// contentTypeFor решает, с каким типом отдаём сегмент ТВ. Не тот тип — и плеер
// откажется играть поток, хотя сегменты на месте.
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
}

func (e *rawFetchEngine) FetchRaw(_ context.Context, path string) ([]byte, error) {
	e.path = path
	return []byte("#EXTM3U\nvideo.m3u8\n"), nil
}

func TestMasterPlaylistPassesTorrentFileID(t *testing.T) {
	engine := &rawFetchEngine{}
	p := &Proxy{engine: engine}
	s := &playback.Session{ID: "s_7f3a", SourceType: "torrent", Hash: "abc123", FileID: 7}
	if _, err := p.MasterPlaylist(context.Background(), s); err != nil {
		t.Fatalf("MasterPlaylist: %v", err)
	}
	if want := "/gst/abc123/master.m3u8?index=7"; engine.path != want {
		t.Fatalf("GST master path = %q, ожидалось %q", engine.path, want)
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

// Stop удаляет каталог сессии через os.RemoveAll. Идентификатор приходит из URL,
// поэтому всё, что выходит за cacheDir, должно отклоняться ДО работы с диском.
func TestStopRejectsEscapingSession(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victimDir := filepath.Join(root, "data")
	victim := filepath.Join(victimDir, "library.db")
	if err := os.WriteFile(victim, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(config.Default(), nil, playback.NewRegistry(nil), nil, nil, cacheDir)
	for _, session := range []string{"..", "../..", "../../..", "../../../data", "../../data", "s_7f3a/../..", ""} {
		p.Stop(session)
		if _, err := os.Stat(victim); err != nil {
			t.Fatalf("Stop(%q) удалил данные за пределами cacheDir: %v", session, err)
		}
	}
	// Штатная сессия по-прежнему убирает свой каталог.
	own := filepath.Join(cacheDir, "s_7f3a")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	p.Stop("s_7f3a")
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("каталог штатной сессии не удалён: %v", err)
	}
}

func TestStartAndFileRejectInvalidSession(t *testing.T) {
	p := New(config.Default(), nil, playback.NewRegistry(nil), nil, nil, t.TempDir())
	if err := p.Start(context.Background(), &playback.Session{ID: "../../evil"}, LocalSource{Path: "x.mkv"}); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("Start с некорректным id = %v, ожидалось ErrInvalidSession", err)
	}
	if _, _, err := p.File(context.Background(), &playback.Session{ID: "../x"}, "seg0.ts"); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("File с некорректным id = %v, ожидалось ErrInvalidSession", err)
	}
	if _, err := p.MasterPlaylist(context.Background(), &playback.Session{ID: ".."}); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("MasterPlaylist с некорректным id = %v, ожидалось ErrInvalidSession", err)
	}
}

func TestSymlinkRejectedAndSegmentStreamedWithPlaylistCap(t *testing.T) {
	cacheDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.ts")
	if err := os.WriteFile(outside, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(cacheDir, "s_7f3a")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(config.Default(), nil, playback.NewRegistry(nil), nil, nil, cacheDir)
	sess := &playback.Session{ID: "s_7f3a", SourceType: "file"}

	// 1. Потоковая раздача реального сегмента с поддержкой Range.
	segPath := filepath.Join(sessDir, "seg-000001.m4s")
	if err := os.WriteFile(segPath, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_7f3a/seg-000001.m4s", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	if err := p.ServeFile(context.Background(), rec, req, sess, "seg-000001.m4s", ""); err != nil {
		t.Fatalf("ServeFile: %v", err)
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123" {
		t.Fatalf("ServeFile Range: status=%d body=%q, ожидалось 206 '0123'", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("Content-Type = %q, ожидалось video/mp4", ct)
	}

	// 2. Плейлист > 2 МБ отвергается с ErrPlaylistTooLarge.
	bigM3U8 := filepath.Join(sessDir, "huge.m3u8")
	if err := os.WriteFile(bigM3U8, bytes.Repeat([]byte("#EXTINF:4.0,\nseg.ts\n"), (maxPlaylistBytes/20)+64), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.FileRequest(context.Background(), sess, "huge.m3u8", ""); !errors.Is(err, ErrPlaylistTooLarge) {
		t.Fatalf("huge.m3u8: err = %v, ожидалось ErrPlaylistTooLarge", err)
	}

	// 3. Симлинк наружу из каталога сессии отвергается с ErrInvalidFileName.
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(sessDir, "evil.ts")
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if _, _, err := p.FileRequest(context.Background(), sess, "evil.ts", ""); !errors.Is(err, ErrInvalidFileName) {
			t.Fatalf("FileRequest по симлинку = %v, ожидалось ErrInvalidFileName", err)
		}
		recSym := httptest.NewRecorder()
		reqSym := httptest.NewRequest(http.MethodGet, "/api/v1/hls/s_7f3a/evil.ts", nil)
		if err := p.ServeFile(context.Background(), recSym, reqSym, sess, "evil.ts", ""); !errors.Is(err, ErrInvalidFileName) {
			t.Fatalf("ServeFile по симлинку = %v, ожидалось ErrInvalidFileName", err)
		}
		if strings.Contains(recSym.Body.String(), "top-secret") {
			t.Fatal("утечка содержимого по симлинку")
		}
	}
}

