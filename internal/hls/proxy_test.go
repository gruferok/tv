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

// TestStopRejectsSessionIDOutsideCache — регрессия на блокер B-1 (ревью 29.10.2026).
//
// net/http раскодирует %2e%2e в «..», а HLS.Stop делал filepath.Join(cacheDir, session)
// и os.RemoveAll: POST /api/v1/play/%2e%2e%2f%2e%2e/stop стирал весь data/ вместе с
// library.db. Теперь Stop обязан отказаться от любого идентификатора, которого нет
// среди наших (буквы, цифры, «_», «-»).
func TestStopRejectsSessionIDOutsideCache(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "cache", "hls")
	if err := os.MkdirAll(filepath.Join(cache, "s_0123abcd"), 0o755); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(data, "library.db")
	if err := os.WriteFile(library, []byte("не удалять"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := New(nil, nil, nil, nil, nil, cache)
	for _, id := range []string{"", ".", "..", "../..", "../../data", `..\..`, "s_1/../../..", "..%2f..", "s_0123abcd/../.."} {
		p.Stop(id)
		if _, err := os.Stat(library); err != nil {
			t.Fatalf("Stop(%q) удалил data/library.db: %v", id, err)
		}
		if _, err := os.Stat(filepath.Join(cache, "s_0123abcd")); err != nil {
			t.Fatalf("Stop(%q) снёс чужой каталог сессии: %v", id, err)
		}
	}

	// Свой каталог по-прежнему чистится — иначе кэш сессий перестанет освобождаться.
	p.Stop("s_0123abcd")
	if _, err := os.Stat(filepath.Join(cache, "s_0123abcd")); !os.IsNotExist(err) {
		t.Fatalf("Stop валидной сессии не удалил её кэш: %v", err)
	}
}

// TestFileRejectsForeignSession — HLS.File тоже не должен ходить за пределы кэша.
func TestFileRejectsForeignSession(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(nil, nil, nil, nil, nil, cache)
	for _, id := range []string{"../..", "..", ""} {
		if _, _, err := p.File(context.Background(), &playback.Session{ID: id}, "seg0.ts"); err == nil {
			t.Fatalf("File с сессией %q не вернул ошибку", id)
		}
		if _, err := p.sessionDir(id); err == nil {
			t.Fatalf("sessionDir(%q) не вернул ошибку", id)
		}
	}
	if dir, err := p.sessionDir("s_0123abcd"); err != nil || dir != filepath.Join(cache, "s_0123abcd") {
		t.Fatalf("sessionDir валидной сессии = %q, %v", dir, err)
	}
}

// TestCleanRel — маршрут /hls/{session}/{file...} пускает подкаталоги
// (seg/0001.ts, subs/eng.m3u8), но не выпускает за каталог сессии.
func TestCleanRel(t *testing.T) {
	good := map[string]string{
		"seg0.ts":         "seg0.ts",
		"seg/0001.ts":     "seg/0001.ts",
		"subs/eng.m3u8":   "subs/eng.m3u8",
		"a/b/c/init.mp4":  "a/b/c/init.mp4",
		"index.m3u8":      "index.m3u8",
		"файл с пробелом": "файл с пробелом",
	}
	for in, want := range good {
		if got, err := cleanRel(in); err != nil || got != want {
			t.Errorf("cleanRel(%q) = (%q, %v), ожидалось %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "/etc/passwd", "../data/library.db", "seg/../../data/x", "..", ".",
		"seg//0001.ts", "seg/./0001.ts", `seg\0001.ts`, "seg/0001.ts/", "//x",
	}
	for _, in := range bad {
		if got, err := cleanRel(in); err == nil {
			t.Errorf("cleanRel(%q) = %q, ожидалась ошибка", in, got)
		}
	}
}

// TestLocalURI — ссылки из плейлиста TorrServer лежат в подкаталогах; раньше от
// абсолютного адреса оставалось только последнее имя, и сегменты отдавали 404.
func TestLocalURI(t *testing.T) {
	cases := []struct{ in, want string }{
		{"seg0.ts", "seg0.ts"},
		{"seg/0001.ts", "seg/0001.ts"},
		{"http://127.0.0.1:8090/gst/abc123/seg/0001.ts", "seg/0001.ts"},
		{"http://127.0.0.1:8090/gst/abc123/master.m3u8?index=2", "master.m3u8?index=2"},
		{"http://127.0.0.1:8090/static/seg/7.ts", "static/seg/7.ts"},
		{"https://example.org/hls/subs/eng.m3u8?x=1", "hls/subs/eng.m3u8?x=1"},
	}
	for _, c := range cases {
		if got := localURI(c.in); got != c.want {
			t.Errorf("localURI(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}

// TestRewritePlaylistKeepsSubdirs — то же самое, но на уровне всего плейлиста:
// подкаталог и query сохраняются, токен дописывается к каждому URI.
func TestRewritePlaylistKeepsSubdirs(t *testing.T) {
	cfg := &config.Config{Auth: config.Auth{Token: "t0k"}}
	p := New(cfg, nil, nil, nil, nil, t.TempDir())
	raw := []byte("#EXTM3U\n#EXT-X-MAP:URI=\"init/init.mp4\"\n" +
		"http://127.0.0.1:8090/gst/abc/seg/0001.ts\n" +
		"subs/eng.m3u8\n")
	out := string(p.rewritePlaylist(nil, raw, &playback.Session{ID: "s_1"}, ""))
	for _, want := range []string{
		`URI="init/init.mp4?token=t0k"`,
		"seg/0001.ts?token=t0k",
		"subs/eng.m3u8?token=t0k",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("в плейлисте нет %q:\n%s", want, out)
		}
	}
}

// TestWaitSegmentsShortClip — файл короче двух сегментов не должен ждать полный
// playTimeoutSec и отдавать 424: ffmpeg уже закончил, сегмент есть, играть можно.
func TestWaitSegmentsShortClip(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	dir := filepath.Join(cache, "s_0123abcd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "seg0.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(nil, nil, nil, nil, nil, cache)
	// Процесса в реестре нет — значит он уже завершился.
	start := time.Now()
	if err := p.waitSegments(context.Background(), "s_0123abcd", 2, 30*time.Second); err != nil {
		t.Fatalf("короткий клип: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("ждали %v — короткий клип не должен упираться в таймаут", d)
	}
}

// TestWaitSegmentsNoOutput — ffmpeg умер, не записав ничего: ошибка сразу, а не
// через playTimeoutSec, иначе клиент 20 с показывает «Подготавливаю поток…».
func TestWaitSegmentsNoOutput(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(filepath.Join(cache, "s_0123abcd"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(nil, nil, nil, nil, nil, cache)
	start := time.Now()
	err := p.waitSegments(context.Background(), "s_0123abcd", 2, 30*time.Second)
	if err == nil {
		t.Fatal("ожидалась ошибка: сегментов нет")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("ждали %v — ошибка должна быть сразу", d)
	}
}
