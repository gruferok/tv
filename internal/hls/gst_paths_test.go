package hls

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/playback"
	"orc/internal/torrent"
)

// gstEngine отдаёт заданный upstream-ответ и запоминает путь запроса.
type gstEngine struct {
	torrent.Engine
	lastPath string
	body     string
}

func (e *gstEngine) FetchRaw(_ context.Context, path string) ([]byte, error) {
	e.lastPath = path
	return []byte(e.body), nil
}

func (e *gstEngine) Heartbeat(_ context.Context, _ string) error {
	return nil
}

func torrentProxyWithToken(body string) (*Proxy, *gstEngine) {
	engine := &gstEngine{body: body}
	cfg := &config.Config{}
	cfg.Auth.Token = "abc"
	return &Proxy{cfg: cfg, engine: engine}, engine
}

// TorrServer отдаёт вложенные сегменты: seg/1.m4s, subs/ru.m3u8, init.mp4?audio=…
// Раньше File запрещал «/», а маршрут принимал один {file} — на такие запросы
// возвращался 404 (ревью 2026-10-29, C07).
func TestFileRequestAllowsNestedSegment(t *testing.T) {
	p, engine := torrentProxyWithToken("segment")
	s := &playback.Session{ID: "s_7f3a", SourceType: "torrent", Hash: "abc123", FileID: 7}
	if _, _, err := p.FileRequest(context.Background(), s, "seg/1.m4s", ""); err != nil {
		t.Fatalf("вложенный сегмент: %v", err)
	}
	if want := "/gst/abc123/seg/1.m4s"; engine.lastPath != want {
		t.Fatalf("upstream path = %q, ожидалось %q", engine.lastPath, want)
	}
}

// Query upstream нельзя терять (video.m3u8?audio=2), а наш token — нельзя
// пересылать в TorrServer.
func TestFileRequestKeepsUpstreamQueryWithoutToken(t *testing.T) {
	p, engine := torrentProxyWithToken("#EXTM3U\n")
	s := &playback.Session{ID: "s_7f3a", SourceType: "torrent", Hash: "abc123", FileID: 7}
	if _, _, err := p.FileRequest(context.Background(), s, "video.m3u8", "audio=2&token=abc"); err != nil {
		t.Fatalf("вариант: %v", err)
	}
	if !strings.Contains(engine.lastPath, "audio=2") {
		t.Fatalf("query upstream потерян: %q", engine.lastPath)
	}
	if strings.Contains(engine.lastPath, "token=") {
		t.Fatalf("наш токен ушёл в TorrServer: %q", engine.lastPath)
	}
	if !strings.Contains(engine.lastPath, "index=7") {
		t.Fatalf("не указан index файла раздачи: %q", engine.lastPath)
	}
}

func TestNormalizeFileNameRejectsEscapes(t *testing.T) {
	bad := []string{"", "/", "../x", "seg/../../x", "/etc/passwd", `seg\1.m4s`, "..", "./../x", strings.Repeat("a", 600)}
	for _, name := range bad {
		if _, err := NormalizeFileName(name); !errors.Is(err, ErrInvalidFileName) {
			t.Errorf("NormalizeFileName(%q) = %v, ожидалось ErrInvalidFileName", name, err)
		}
	}
	good := map[string]string{
		"seg/1.m4s":   "seg/1.m4s",
		"subs/ru.vtt": "subs/ru.vtt",
		"./seg/1.m4s": "seg/1.m4s",
		"init.mp4":    "init.mp4",
		"a/../b/c.ts": "b/c.ts",
	}
	for in, want := range good {
		got, err := NormalizeFileName(in)
		if err != nil || got != want {
			t.Errorf("NormalizeFileName(%q) = (%q, %v), ожидалось %q", in, got, err, want)
		}
	}
}

// Хвост адреса TorrServer переписывается на наш путь, а чужой абсолютный адрес
// остаётся как есть и НЕ получает токен: иначе #EXT-X-KEY:URI="https://чужой/…"
// уносил бы токен orc наружу (ревью 2026-10-29, C07).
func TestRewritePlaylistURIs(t *testing.T) {
	p, _ := torrentProxyWithToken("")
	s := &playback.Session{ID: "s_7f3a", SourceType: "torrent", Hash: "abc123"}
	in := strings.Join([]string{
		"#EXTM3U",
		`#EXT-X-KEY:METHOD=AES-128,URI="https://example.invalid/key"`,
		`#EXT-X-MAP:URI="init.mp4"`,
		"#EXTINF:4.0,",
		"http://127.0.0.1:8090/gst/abc123/seg/1.m4s?x=1",
		"#EXTINF:4.0,",
		"seg/2.m4s",
		"",
	}, "\n")
	out := string(p.rewritePlaylist(context.Background(), []byte(in), s, "subs/ru.m3u8"))
	if strings.Contains(out, "token=") && strings.Contains(out, "example.invalid/key?token") {
		t.Fatalf("токен ушёл на внешний хост:\n%s", out)
	}
	if !strings.Contains(out, `URI="https://example.invalid/key"`) {
		t.Fatalf("внешний URI изменён:\n%s", out)
	}
	if !strings.Contains(out, "seg/1.m4s?x=1&token=abc") {
		t.Fatalf("сегмент TorrServer не переписан на локальный путь:\n%s", out)
	}
	// Плейлист во вложенном каталоге: относительная ссылка сохраняет каталог.
	if !strings.Contains(out, "subs/seg/2.m4s?token=abc") {
		t.Fatalf("ссылка из subs/ не учла каталог плейлиста:\n%s", out)
	}
	// init.mp4 внутри тега получает токен: иначе AVPlay ловит 401 на fMP4.
	if !strings.Contains(out, `URI="subs/init.mp4?token=abc"`) {
		t.Fatalf("URI-атрибут без токена:\n%s", out)
	}
}

// Локальная сессия отдаёт вложенный сегмент из кэша и не выпускает за каталог.
func TestFileRequestLocalNested(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "hls")
	own := filepath.Join(cache, "s_7f3a", "seg")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "1.m4s"), []byte("seg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "secret.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(config.Default(), nil, nil, nil, nil, cache)
	s := &playback.Session{ID: "s_7f3a", SourceType: "file", Mode: playback.ModeRemux}
	body, ct, err := p.FileRequest(context.Background(), s, "seg/1.m4s", "")
	if err != nil || string(body) != "seg" || ct != "video/mp4" {
		t.Fatalf("вложенный сегмент: body=%q ct=%q err=%v", body, ct, err)
	}
	if _, _, err := p.FileRequest(context.Background(), s, "../secret.ts", ""); !errors.Is(err, ErrInvalidFileName) {
		t.Fatalf("выход из каталога сессии: %v, ожидалось ErrInvalidFileName", err)
	}
}
