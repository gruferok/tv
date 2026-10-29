package hls

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// TestProxyStopStaysInsideCacheDir — очистка кэша сессии не должна выходить за
// пределы каталога кэша.
//
// Регрессия (ревью агентов 7/8/10, X-1): Stop(session) делает
// os.RemoveAll(filepath.Join(cacheDir, session)), а session приходит из URL —
// «..» в нём уводит Join на уровень выше (данные установки, конфиг).
func TestProxyStopStaysInsideCacheDir(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "data", "cache", "hls")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("не создать каталог кэша: %v", err)
	}
	// Приманки: родительский каталог данных и сам каталог кэша.
	dataSentinel := filepath.Join(root, "data", "library.db")
	if err := os.MkdirAll(filepath.Dir(dataSentinel), 0o755); err != nil {
		t.Fatalf("не создать каталог данных: %v", err)
	}
	if err := os.WriteFile(dataSentinel, []byte("db"), 0o644); err != nil {
		t.Fatalf("не создать %s: %v", dataSentinel, err)
	}

	p := &Proxy{cacheDir: cache, procs: map[string]*execx.Process{}, errs: map[string]error{}}
	for _, session := range []string{"..", "../..", "../../..", `..\..`, "s_ok/../../.."} {
		p.Stop(session)
	}
	if _, err := os.Stat(dataSentinel); err != nil {
		t.Fatalf("файл данных удалён: %v", err)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("каталог кэша удалён: %v", err)
	}

	// Штатная очистка сессии работает как прежде.
	sessionDir := filepath.Join(cache, "s_abc12345")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("не создать каталог сессии: %v", err)
	}
	p.Stop("s_abc12345")
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Fatalf("каталог сессии не удалён: %v", err)
	}
}

// TestWithinDir — проверка «путь внутри каталога».
func TestWithinDir(t *testing.T) {
	base := filepath.Join("data", "cache", "hls")
	cases := []struct {
		p    string
		want bool
	}{
		{filepath.Join(base, "s_1"), true},
		{filepath.Join(base, "s_1", "seg0.ts"), true},
		{base, false},
		{filepath.Join("data", "cache"), false},
		{filepath.Join("data", "cache", "hls", ".."), false},
		{filepath.Join("data", "other"), false},
		{filepath.Join("data", "cache", "hls", "..", ".."), false},
	}
	for _, c := range cases {
		if got := withinDir(base, c.p); got != c.want {
			t.Errorf("withinDir(%q, %q) = %v, ожидалось %v", base, c.p, got, c.want)
		}
	}
}

// TestWithAuthDoesNotLeakTokenToExternalURI — токен orc не должен уходить на
// внешний хост: в абсолютный URI (например, ключ шифрования на CDN) он не
// дописывается.
//
// Регрессия (ревью 6 §3 / 10 §10-05, rev/2.md X-5): withAuth дописывал
// «?token=…» к любому URI, включая абсолютные.
func TestWithAuthDoesNotLeakTokenToExternalURI(t *testing.T) {
	cfg := &config.Config{}
	cfg.Auth.Token = "secret-token"
	p := &Proxy{cfg: cfg}

	// Внешний ключ шифрования — токен уходить не должен.
	got := p.withAuthAttrs(`#EXT-X-KEY:METHOD=AES-128,URI="https://cdn.example.org/key.bin"`)
	if strings.Contains(got, "token=") {
		t.Fatalf("токен ушёл во внешний URI: %s", got)
	}
	if !strings.Contains(got, `URI="https://cdn.example.org/key.bin"`) {
		t.Fatalf("внешний URI изменён: %s", got)
	}
	// Абсолютный URI — тоже не трогаем: upstream-плейлист не знает наш адрес,
	// а токен в чужой ссылке — это утечка (и в нашей тоже лишний риск).
	own := p.withAuthAttrs(`#EXT-X-MAP:URI="http://orc.example.invalid:8001/api/v1/hls/s_1/init.mp4"`)
	if strings.Contains(own, "token=") {
		t.Fatalf("токен дописан к абсолютному URI: %s", own)
	}
	// Относительные ссылки — с токеном (иначе ТВ получит 401 на сегменты).
	if got := p.withAuthAttrs(`#EXT-X-MAP:URI="init.mp4"`); got != `#EXT-X-MAP:URI="init.mp4?token=secret-token"` {
		t.Fatalf("относительный URI без токена: %s", got)
	}
	if got := p.withAuth("seg1.ts"); !strings.Contains(got, "token=") {
		t.Fatalf("относительная ссылка без токена: %s", got)
	}
	// Плейлист TorrServer: абсолютный адрес мотора превращается в относительный
	// (ТВ ходит только к orc) — и токен там нужен.
	raw := []byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://cdn.example.org/key.bin\"\nseg0.ts\n")
	s := &playback.Session{ID: "s_1"}
	out := string(p.rewritePlaylist(context.Background(), raw, s, ""))
	if strings.Contains(out, "cdn.example.org/key.bin?token=") {
		t.Fatalf("токен ушёл во внешний ключ: %s", out)
	}
	if !strings.Contains(out, "seg0.ts?token=") {
		t.Fatalf("сегмент без токена: %s", out)
	}
}
