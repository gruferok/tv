package hls

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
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
	s := &playback.Session{SourceType: "torrent", Hash: "abc123", FileID: 7}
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

// TestSafeSessionID — белый список идентификаторов: всё, что содержит
// разделители или «..», отклоняется (защита Stop от выхода за кэш, R7-1).
func TestSafeSessionID(t *testing.T) {
	ok := []string{"s_0badc0de", "p_1234", "ABC-def_9"}
	bad := []string{"", "..", "../../data", "a/b", "a\\b", "s 1", strings.Repeat("x", 65)}
	for _, id := range ok {
		if !SafeSessionID(id) {
			t.Errorf("SafeSessionID(%q) = false, ожидалось true", id)
		}
	}
	for _, id := range bad {
		if SafeSessionID(id) {
			t.Errorf("SafeSessionID(%q) = true, ожидалось false", id)
		}
	}
}

// TestStopRejectsTraversal — Stop не трогает ничего за пределами каталога
// кэша: раньше PathValue «..%2f..» доходил до os.RemoveAll и стирал
// соседние каталоги (ревью 25.10.2026, R7-1, аг.8 §3.1).
func TestStopRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "cache", "hls")
	victim := filepath.Join(root, "cache", "victim")
	good := filepath.Join(cache, "s_good")
	for _, d := range []string{victim, good} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("подготовка каталогов: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("файл жертвы: %v", err)
	}

	p := &Proxy{cacheDir: cache}
	p.Stop("../victim")
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("Stop с «..» удалил чужой каталог: %v", err)
	}
	p.Stop("s_good")
	if _, err := os.Stat(good); !os.IsNotExist(err) {
		t.Fatalf("легитимная сессия не удалена: %v", err)
	}
}

// TestSafeRelPath — подкаталоги upstream-плейлистов разрешены, выход из
// кэша сессии («..», пустые сегменты, «\») запрещён (R7-2/R7-1).
func TestSafeRelPath(t *testing.T) {
	ok := []string{"seg-000001.ts", "subs/ru.m3u8", "seg/x.m4s", "a/b/c.m3u8", "movie..mkv"}
	bad := []string{"", "..", "../x", "a/../../b", "a//b", "./x", "a/./b", `a\b`, "a/\x00b"}
	for _, name := range ok {
		if !safeRelPath(name) {
			t.Errorf("safeRelPath(%q) = false, ожидалось true", name)
		}
	}
	for _, name := range bad {
		if safeRelPath(name) {
			t.Errorf("safeRelPath(%q) = true, ожидалось false", name)
		}
	}
}

// TestFileForwardsQueryToTorrent — параметры запроса ТВ (index=…) уходят
// к TorrServer вместе с именем, а traversal отклоняется до любых запросов
// (ревью 25.10: R7-2, аг.10 №05).
func TestFileForwardsQueryToTorrent(t *testing.T) {
	engine := &rawFetchEngine{}
	p := &Proxy{engine: engine}
	s := &playback.Session{SourceType: "torrent", Hash: "abc123"}

	if _, ct, err := p.File(context.Background(), s, "video.m3u8", "index=5"); err != nil {
		t.Fatalf("File(video.m3u8): %v", err)
	} else if ct != "application/vnd.apple.mpegurl" {
		t.Errorf("Content-Type = %q", ct)
	}
	if want := "/gst/abc123/video.m3u8?index=5"; engine.path != want {
		t.Fatalf("GST path = %q, ожидалось %q", engine.path, want)
	}

	if _, _, err := p.File(context.Background(), s, "../secrets", ""); err == nil {
		t.Fatal("File обязан отклонять «..» в имени")
	}
	if _, _, err := p.File(context.Background(), s, "", ""); err == nil {
		t.Fatal("File обязан отклонять пустое имя")
	}
}

// TestStartOrphanKilledOnSegmentTimeout — неудачный старт (таймаут прогрева)
// не оставляет сироту: процесс гасится, из p.procs и ключа супервизора уходит
// (агент6 №4, аг.10 №06 — «повторный play падал уже запущен»).
func TestStartOrphanKilledOnSegmentTimeout(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("нет sh — пропускаем")
	}
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "fake-ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.FFmpeg.Path = fake
	cfg.Playback.PlayTimeoutSec = 1 // прогрев не случится — ждём 1 с
	cfg.Log.Dir = filepath.Join(tmp, "logs")
	cache := filepath.Join(tmp, "cache")
	sup := execx.New(nil)
	p := New(cfg, nil, nil, sup, nil, cache)
	s := &playback.Session{ID: "s_orph", SourceType: "file", Mode: playback.ModeRemux}
	src := LocalSource{Path: filepath.Join(tmp, "in.mkv")}

	if err := p.Start(context.Background(), s, src); err == nil {
		t.Fatal("таймаут прогрева ожидался")
	}
	p.mu.Lock()
	n := len(p.procs)
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("procs = %d, ожидалась чистка (сирота осталась)", n)
	}

	// Ключ должен освободиться (Wait-горутина убирает запись не мгновенно).
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := p.Start(context.Background(), s, src)
		if err == nil || !strings.Contains(err.Error(), "уже запущен") {
			break // либо прошло, либо ошибка НЕ про занятый ключ — это норма
		}
		if time.Now().After(deadline) {
			t.Fatalf("ключ ffmpeg-сессии не освободился: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.Stop(s.ID)
}

// TestFFmpegArgsCarryBudget — транскод несёт измеримые -maxrate/-bufsize из
// бюджета канала (агент10 №12): раньше ограничение не попадало в аргументы.
func TestFFmpegArgsCarryBudget(t *testing.T) {
	cfg := config.Default()
	p := &Proxy{cfg: cfg}
	s := &playback.Session{ID: "s_bud", Mode: playback.ModeTranscode}
	src := LocalSource{Path: filepath.Join(t.TempDir(), "in.mkv"), BudgetKbps: 63000, HDR: "hdr10"}
	args := strings.Join(p.ffmpegArgs(s, src, t.TempDir()), " ")
	if !strings.Contains(args, "-maxrate 63000k") {
		t.Errorf("нет -maxrate 63000k: %s", args)
	}
	if !strings.Contains(args, "-bufsize 126000k") {
		t.Errorf("нет -bufsize 126000k: %s", args)
	}
}
