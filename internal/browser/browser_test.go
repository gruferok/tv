package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
)

type fakeCDPConn struct {
	mu       sync.Mutex
	closed   bool
	closedCh chan struct{}
	inbox    chan []byte
	targets  int
	sessions map[string]string // sessionId -> targetId
	urls     map[string]string // sessionId -> url
	windows  map[int]map[string]any
	inputs   []string
	loaded   []string
}

func newFakeCDPConn() *fakeCDPConn {
	return &fakeCDPConn{
		closedCh: make(chan struct{}),
		inbox:    make(chan []byte, 128),
		sessions: map[string]string{},
		urls:     map[string]string{},
		windows:  map[int]map[string]any{},
	}
}

func (f *fakeCDPConn) pushJSON(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case <-f.closedCh:
	case f.inbox <- raw:
	}
}

func (f *fakeCDPConn) WriteJSON(v any) error {
	select {
	case <-f.closedCh:
		return errors.New("closed")
	default:
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var req struct {
		ID        int64          `json:"id"`
		Method    string         `json:"method"`
		SessionID string         `json:"sessionId"`
		Params    map[string]any `json:"params"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return err
	}

	f.mu.Lock()
	var result any = map[string]any{}
	var postEvents []map[string]any

	switch req.Method {
	case "Target.createTarget":
		f.targets++
		tid := "t_" + string(rune('0'+f.targets))
		result = map[string]any{"targetId": tid}
	case "Target.attachToTarget":
		tid, _ := req.Params["targetId"].(string)
		sid := "s_" + tid
		f.sessions[sid] = tid
		result = map[string]any{"sessionId": sid}
	case "Target.closeTarget":
		tid, _ := req.Params["targetId"].(string)
		for sid, mapped := range f.sessions {
			if mapped == tid {
				delete(f.sessions, sid)
			}
		}
		result = map[string]any{"success": true}
	case "Page.navigate":
		u, _ := req.Params["url"].(string)
		f.urls[req.SessionID] = u
		result = map[string]any{"frameId": "f_main"}
		postEvents = append(postEvents, map[string]any{
			"method":    "Page.frameNavigated",
			"sessionId": req.SessionID,
			"params":    map[string]any{"frame": map[string]any{"id": "f_main", "url": u}},
		})
		switch {
		case strings.Contains(u, "/master"):
			postEvents = append(postEvents, map[string]any{
				"method":    "Network.responseReceived",
				"sessionId": req.SessionID,
				"params": map[string]any{
					"response": map[string]any{
						"url":            "https://cdn.example.test/vod/master.m3u8",
						"mimeType":       "application/vnd.apple.mpegurl",
						"requestHeaders": map[string]string{"Referer": u, "User-Agent": "MockChrome/138"},
					},
				},
			})
		case strings.Contains(u, "/drm"):
			postEvents = append(postEvents, map[string]any{
				"method":    "Network.responseReceived",
				"sessionId": req.SessionID,
				"params": map[string]any{
					"response": map[string]any{
						"url":      "https://cdn.example.test/drm/manifest.m3u8",
						"mimeType": "application/vnd.apple.mpegurl",
					},
				},
			})
		}
	case "Network.getCookies":
		result = map[string]any{
			"cookies": []map[string]any{
				{"name": "sid", "value": "cookie_val_42", "domain": ".example.test"},
			},
		}
	case "Runtime.evaluate":
		u := f.urls[req.SessionID]
		isDRM := strings.Contains(u, "/drm")
		result = map[string]any{
			"result": map[string]any{
				"type": "object",
				"value": map[string]any{
					"title":      "Mock Video Title",
					"duration":   3600.0,
					"drm":        isDRM,
					"currentSrc": "",
				},
			},
		}
	case "Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Input.insertText":
		f.inputs = append(f.inputs, req.Method)
	case "Browser.getWindowForTarget":
		result = map[string]any{"windowId": 7}
	case "Browser.setWindowBounds":
		wid := 1
		if v, ok := req.Params["windowId"].(float64); ok {
			wid = int(v)
		}
		if b, ok := req.Params["bounds"].(map[string]any); ok {
			f.windows[wid] = b
		}
	case "Extensions.loadUnpacked":
		p, _ := req.Params["path"].(string)
		f.loaded = append(f.loaded, p)
		result = map[string]any{"id": "ext_" + filepath.Base(p)}
	}
	f.mu.Unlock()

	f.pushJSON(map[string]any{"id": req.ID, "result": result})
	for _, ev := range postEvents {
		f.pushJSON(ev)
	}
	return nil
}

func (f *fakeCDPConn) ReadJSON(v any) error {
	select {
	case <-f.closedCh:
		return errors.New("closed")
	case raw := <-f.inbox:
		return json.Unmarshal(raw, v)
	}
}

func (f *fakeCDPConn) Close() error {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		close(f.closedCh)
	}
	f.mu.Unlock()
	return nil
}

type fakeProcess struct {
	mu      sync.Mutex
	running bool
	stopped int
	doneCh  chan struct{}
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{running: true, doneCh: make(chan struct{})}
}

func (p *fakeProcess) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running
}

func (p *fakeProcess) Done() <-chan struct{} { return p.doneCh }

func (p *fakeProcess) ExitErr() error { return nil }

func (p *fakeProcess) Stop(_ time.Duration) error {
	p.mu.Lock()
	if p.running {
		p.running = false
		p.stopped++
		close(p.doneCh)
	}
	p.mu.Unlock()
	return nil
}

type fakeStarter struct {
	mu    sync.Mutex
	procs []*fakeProcess
	cmds  []execx.Cmd
}

func (s *fakeStarter) Start(_ context.Context, cmd execx.Cmd) (ProcessHandle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := newFakeProcess()
	s.procs = append(s.procs, p)
	s.cmds = append(s.cmds, cmd)
	return p, nil
}

func TestValidateConfigAndURL(t *testing.T) {
	def := config.Default().Browser
	if err := ValidateConfig(def); err != nil {
		t.Fatalf("ожидалась валидная конфигурация по умолчанию, получено: %v", err)
	}

	badMode := def
	badMode.LaunchMode = "remote"
	if err := ValidateConfig(badMode); !errors.Is(err, ErrBadInput) {
		t.Fatalf("ожидался ErrBadInput на неверный launchMode, получено: %v", err)
	}

	badPort := def
	badPort.RemoteDebugPort = 80
	if err := ValidateConfig(badPort); !errors.Is(err, ErrBadInput) {
		t.Fatalf("ожидался ErrBadInput на привилегированный порт, получено: %v", err)
	}

	badTabs := def
	badTabs.MaxTabs = 99
	if err := ValidateConfig(badTabs); !errors.Is(err, ErrBadInput) {
		t.Fatalf("ожидался ErrBadInput на maxTabs=99, получено: %v", err)
	}

	if _, err := ValidateTargetURL("https://cinema.example.test/watch/1"); err != nil {
		t.Fatalf("валидный https URL отклонён: %v", err)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "file:///etc/passwd", "ftp://host/a.mp4"} {
		if _, err := ValidateTargetURL(bad); !errors.Is(err, ErrBadInput) {
			t.Fatalf("URL %q должен отклоняться с ErrBadInput, получено: %v", bad, err)
		}
	}
}

func TestBuildChromeArgsAndWatchdog(t *testing.T) {
	b := config.Default().Browser
	args, warns := BuildChromeArgs(b, "/tmp/orc-profile", []string{"/tmp/ext-ubol"})
	joined := strings.Join(args, " ")
	for _, must := range []string{
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=9222",
		"--mute-audio",
		"--window-position=-3000,0",
		"--enable-unsafe-extension-debugging",
		"--disable-extensions-except=/tmp/ext-ubol",
		"--load-extension=/tmp/ext-ubol",
	} {
		if !strings.Contains(joined, must) {
			t.Fatalf("в аргументах запуска отсутствует %s: %v", must, args)
		}
	}
	if len(warns) == 0 {
		t.Fatal("ожидалось предупреждение о branded Chrome 137+ и загрузке расширений через CDP Extensions.loadUnpacked")
	}

	bHeadless := b
	bHeadless.LaunchMode = "headless"
	hArgs, _ := BuildChromeArgs(bHeadless, "/tmp/orc-profile", nil)
	if !strings.Contains(strings.Join(hArgs, " "), "--headless=new") {
		t.Fatalf("в headless режиме ожидается --headless=new: %v", hArgs)
	}

	if d := WatchdogBackoff(0); d != time.Second {
		t.Fatalf("backoff(0)=%v, ожидалась 1s", d)
	}
	if d := WatchdogBackoff(10); d != 20*time.Second {
		t.Fatalf("backoff(10)=%v, ожидался потолок 20s", d)
	}
}

func TestExtensionsMV3AndMV2(t *testing.T) {
	dir := t.TempDir()
	mv3Dir := filepath.Join(dir, "ublock-mv3")
	mv2Dir := filepath.Join(dir, "legacy-mv2")
	if err := os.MkdirAll(mv3Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mv2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(mv3Dir, "manifest.json"), []byte(`{"manifest_version":3,"name":"uBOL","version":"1.2.3"}`), 0o644)
	_ = os.WriteFile(filepath.Join(mv2Dir, "manifest.json"), []byte(`{"manifest_version":2,"name":"OldAdblock","version":"0.9"}`), 0o644)

	valid, failed, warns := ScanExtensions(dir)
	if len(warns) == 0 {
		t.Fatal("ScanExtensions должен возвращать информационное примечание по Chrome 137+")
	}
	if len(valid) != 1 || valid[0].Name != "uBOL" {
		t.Fatalf("ожидалось ровно 1 MV3-расширение, получено: %+v", valid)
	}
	if len(failed) != 1 || !strings.Contains(failed[0].Reason, "Manifest V3") {
		t.Fatalf("MV2-расширение должно отклоняться с явной причиной, получено: %+v", failed)
	}

	conn := newFakeCDPConn()
	defer func() { _ = conn.Close() }()
	cdp := NewCDPClient(conn, VersionInfo{Browser: "Chrome/138.0"})
	rep := LoadExtensionsViaCDP(context.Background(), cdp, dir, nil)
	if len(rep.Loaded) != 1 || rep.Loaded[0].ID == "" {
		t.Fatalf("ожидалась загрузка MV3 через Extensions.loadUnpacked: %+v", rep)
	}
	if len(rep.Failed) != 1 {
		t.Fatalf("ожидался отказ для MV2 в отчёте: %+v", rep)
	}
}

func TestSnifferMasterM3U8AndDRM(t *testing.T) {
	master := "#EXTM3U\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1200000,RESOLUTION=854x480\n" +
		"low/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=18500000,RESOLUTION=3840x2160\n" +
		"uhd/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=5400000,RESOLUTION=1920x1080\n" +
		"fhd/index.m3u8\n"

	best, err := ParseMasterM3U8("https://cdn.example.test/vod/master.m3u8", master)
	if err != nil {
		t.Fatalf("ParseMasterM3U8: %v", err)
	}
	if best == nil || best.URL != "https://cdn.example.test/vod/uhd/index.m3u8" || best.Quality != "2160p" {
		t.Fatalf("ожидался выбор 2160p варианта с максимальным BANDWIDTH, получено: %+v", best)
	}

	drmM3U8 := "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://drm\"\n#EXTINF:4.0,\nseg0.ts\n"
	if _, err := ParseMasterM3U8("https://cdn.example.test/drm.m3u8", drmM3U8); !errors.Is(err, ErrDRMProtected) {
		t.Fatalf("ожидался ErrDRMProtected на SAMPLE-AES, получено: %v", err)
	}
	if !DetectManifestDRM(`<MPD><AdaptationSet><ContentProtection schemeIdUri="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"/></AdaptationSet></MPD>`) {
		t.Fatal("ожидалось обнаружение Widevine ContentProtection в DASH MPD")
	}

	cand := StreamCandidate{
		URL:       best.URL,
		Referer:   "https://cinema.example.test/watch",
		UserAgent: "MockChrome/138",
		Cookies:   []CookieKV{{Name: "sid", Value: "v1"}, {Name: "lang", Value: "ru"}},
	}
	hdrs := strings.Join(cand.InputHeaders(), "\n")
	if !strings.Contains(hdrs, "Referer: https://cinema.example.test/watch") || !strings.Contains(hdrs, "Cookie: sid=v1; lang=ru") {
		t.Fatalf("неверные заголовки для ffmpeg: %v", cand.InputHeaders())
	}
}

func TestManagerOpenSniffInputWindowAndPool(t *testing.T) {
	base := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.Browser.MaxTabs = 2
	cfg.Browser.IdleStopSec = 30
	cfg.Browser.SniffTimeoutSec = 5

	extDir := filepath.Join(base, "config", "extensions", "ubol")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(extDir, "manifest.json"), []byte(`{"manifest_version":3,"name":"uBOL","version":"1.0"}`), 0o644)

	conn := newFakeCDPConn()
	defer func() { _ = conn.Close() }()
	starter := &fakeStarter{}

	var clockMu sync.Mutex
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var cdpReady sync.Mutex
	startedProcess := false

	tr := Transport{
		FetchVersion: func(_ context.Context, port int) (VersionInfo, error) {
			cdpReady.Lock()
			ok := startedProcess
			cdpReady.Unlock()
			if !ok {
				return VersionInfo{}, ErrBrowserDown
			}
			return VersionInfo{
				Browser:              "Chrome/138.0",
				UserAgent:            "MockChrome/138",
				WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/browser/fake",
			}, nil
		},
		DialWS: func(_ context.Context, _ string) (Conn, error) {
			return conn, nil
		},
		FetchText: func(_ context.Context, rawURL string, _ map[string]string) ([]byte, string, error) {
			if strings.Contains(rawURL, "drm") {
				return []byte("#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://1\"\n"), "application/vnd.apple.mpegurl", nil
			}
			body := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=3000000,RESOLUTION=1280x720\n720p.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=8500000,RESOLUTION=1920x1080\n1080p.m3u8\n"
			return []byte(body), "application/vnd.apple.mpegurl", nil
		},
	}

	mgr := NewManager(cfg, nil, nil, &Options{
		Transport: tr,
		Starter: processStarterFunc(func(ctx context.Context, cmd execx.Cmd) (ProcessHandle, error) {
			h, err := starter.Start(ctx, cmd)
			cdpReady.Lock()
			startedProcess = true
			cdpReady.Unlock()
			return h, err
		}),
		FindBinary: func(_ string) (string, error) { return "/usr/bin/mock-chrome", nil },
		Now:        nowFn,
		IdleTick:   time.Hour,
	})
	defer mgr.StopAll()

	ctx := context.Background()
	tab1, err := mgr.Open(ctx, "https://cinema.example.test/master")
	if err != nil {
		t.Fatalf("Open tab1: %v", err)
	}
	snap1, best, err := mgr.WaitStream(ctx, tab1.ID, 3*time.Second)
	if err != nil {
		t.Fatalf("WaitStream tab1: %v", err)
	}
	if best.URL != "https://cdn.example.test/vod/1080p.m3u8" || best.Quality != "1080p" {
		t.Fatalf("ожидался выбор 1080p из master.m3u8, получено: %+v", best)
	}
	if len(snap1.Extensions) != 1 || snap1.Extensions[0].Name != "uBOL" {
		t.Fatalf("ожидалось загруженное MV3 расширение, получено: %+v", snap1.Extensions)
	}

	// Ввод и переключение окна.
	if err := mgr.SendInput(ctx, tab1.ID, InputRequest{Type: "mouse", X: 120, Y: 240}); err != nil {
		t.Fatalf("SendInput mouse: %v", err)
	}
	if err := mgr.SendInput(ctx, tab1.ID, InputRequest{Type: "key", Key: "Enter"}); err != nil {
		t.Fatalf("SendInput key: %v", err)
	}
	if err := mgr.SetWindowMode(ctx, tab1.ID, WindowRequest{Mode: "show"}); err != nil {
		t.Fatalf("SetWindowMode show: %v", err)
	}
	afterShow, _ := mgr.Get(tab1.ID)
	if afterShow.WindowMode != "visible" {
		t.Fatalf("ожидался windowMode=visible, получено %s", afterShow.WindowMode)
	}
	if err := mgr.SetWindowMode(ctx, tab1.ID, WindowRequest{Mode: "hide"}); err != nil {
		t.Fatalf("SetWindowMode hide: %v", err)
	}

	// Вторая вкладка — DRM; третья должна упереться в maxTabs=2.
	tab2, err := mgr.Open(ctx, "https://cinema.example.test/drm")
	if err != nil {
		t.Fatalf("Open tab2: %v", err)
	}
	if _, err := mgr.Open(ctx, "https://cinema.example.test/extra"); !errors.Is(err, ErrMaxTabsReached) {
		t.Fatalf("ожидался ErrMaxTabsReached при превышении maxTabs=2, получено: %v", err)
	}
	if _, _, err := mgr.WaitStream(ctx, tab2.ID, 3*time.Second); !errors.Is(err, ErrDRMProtected) {
		t.Fatalf("ожидался ErrDRMProtected на DRM-странице, получено: %v", err)
	}

	// Закрываем обе вкладки и проверяем автоостановку по idleStopSec.
	if err := mgr.Close(ctx, tab1.ID); err != nil {
		t.Fatalf("Close tab1: %v", err)
	}
	if err := mgr.Close(ctx, tab2.ID); err != nil {
		t.Fatalf("Close tab2: %v", err)
	}
	clockMu.Lock()
	now = now.Add(60 * time.Second)
	clockMu.Unlock()
	mgr.checkIdleStop()

	if len(starter.procs) != 1 || starter.procs[0].Running() {
		t.Fatal("процесс фонового браузера должен останавливаться после idleStopSec при 0 открытых вкладок")
	}
}

type processStarterFunc func(ctx context.Context, cmd execx.Cmd) (ProcessHandle, error)

func (f processStarterFunc) Start(ctx context.Context, cmd execx.Cmd) (ProcessHandle, error) {
	return f(ctx, cmd)
}
