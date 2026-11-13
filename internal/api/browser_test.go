package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"orc/internal/browser"
	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/hls"
	orcnet "orc/internal/net"
	"orc/internal/playback"
	"orc/internal/store"
)

type apiFakeCDPConn struct {
	mu       sync.Mutex
	closed   bool
	closedCh chan struct{}
	inbox    chan []byte
	seq      int
	urls     map[string]string
}

func newAPIFakeCDPConn() *apiFakeCDPConn {
	return &apiFakeCDPConn{
		closedCh: make(chan struct{}),
		inbox:    make(chan []byte, 128),
		urls:     map[string]string{},
	}
}

func (c *apiFakeCDPConn) push(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case <-c.closedCh:
	case c.inbox <- raw:
	}
}

func (c *apiFakeCDPConn) WriteJSON(v any) error {
	select {
	case <-c.closedCh:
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

	c.mu.Lock()
	var res any = map[string]any{}
	var evs []map[string]any

	switch req.Method {
	case "Target.createTarget":
		c.seq++
		res = map[string]any{"targetId": "t_" + strconv.Itoa(c.seq)}
	case "Target.attachToTarget":
		tid, _ := req.Params["targetId"].(string)
		res = map[string]any{"sessionId": "s_" + tid}
	case "Target.closeTarget":
		res = map[string]any{"success": true}
	case "Page.navigate":
		u, _ := req.Params["url"].(string)
		c.urls[req.SessionID] = u
		res = map[string]any{"frameId": "f1"}
		evs = append(evs, map[string]any{
			"method":    "Page.frameNavigated",
			"sessionId": req.SessionID,
			"params":    map[string]any{"frame": map[string]any{"id": "f1", "url": u}},
		})
		switch {
		case strings.Contains(u, "/hls"):
			evs = append(evs, map[string]any{
				"method":    "Network.responseReceived",
				"sessionId": req.SessionID,
				"params": map[string]any{
					"response": map[string]any{
						"url":            "https://cdn.example.test/live/master.m3u8",
						"mimeType":       "application/vnd.apple.mpegurl",
						"requestHeaders": map[string]string{"Referer": u},
					},
				},
			})
		case strings.Contains(u, "/drm"):
			evs = append(evs, map[string]any{
				"method":    "Network.responseReceived",
				"sessionId": req.SessionID,
				"params": map[string]any{
					"response": map[string]any{
						"url":      "https://cdn.example.test/drm/index.m3u8",
						"mimeType": "application/vnd.apple.mpegurl",
					},
				},
			})
		}
	case "Network.getCookies":
		res = map[string]any{
			"cookies": []map[string]any{{"name": "auth", "value": "cookie1", "domain": ".example.test"}},
		}
	case "Runtime.evaluate":
		u := c.urls[req.SessionID]
		res = map[string]any{
			"result": map[string]any{
				"type": "object",
				"value": map[string]any{
					"title":      "Cinema 4K Stream",
					"duration":   5400.0,
					"drm":        strings.Contains(u, "/drm"),
					"currentSrc": "",
				},
			},
		}
	case "Browser.getWindowForTarget":
		res = map[string]any{"windowId": 3}
	case "Extensions.loadUnpacked":
		p, _ := req.Params["path"].(string)
		res = map[string]any{"id": "ext_" + filepath.Base(p)}
	}
	c.mu.Unlock()

	c.push(map[string]any{"id": req.ID, "result": res})
	for _, ev := range evs {
		c.push(ev)
	}
	return nil
}

func (c *apiFakeCDPConn) ReadJSON(v any) error {
	select {
	case <-c.closedCh:
		return errors.New("closed")
	case raw := <-c.inbox:
		return json.Unmarshal(raw, v)
	}
}

func (c *apiFakeCDPConn) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.closedCh)
	}
	c.mu.Unlock()
	return nil
}

func newBrowserTestServer(t *testing.T, withBrowser bool) (*Server, *orcnet.Manager) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "orc.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.SetBaseDir(dir)
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.Browser.MaxTabs = 2
	cfg.Browser.SniffTimeoutSec = 1

	extDir := filepath.Join(dir, "config", "extensions", "ubol")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(extDir, "manifest.json"), []byte(`{"manifest_version":3,"name":"uBOL","version":"1.0"}`), 0o644)

	var bmgr *browser.Manager
	if withBrowser {
		conn := newAPIFakeCDPConn()
		t.Cleanup(func() { _ = conn.Close() })
		bmgr = browser.NewManager(cfg, nil, nil, &browser.Options{
			Transport: browser.Transport{
				FetchVersion: func(_ context.Context, _ int) (browser.VersionInfo, error) {
					return browser.VersionInfo{
						Browser:              "Chrome/138.0",
						UserAgent:            "MockChrome/138",
						WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/browser/api",
					}, nil
				},
				DialWS: func(_ context.Context, _ string) (browser.Conn, error) {
					return conn, nil
				},
				FetchText: func(_ context.Context, rawURL string, _ map[string]string) ([]byte, string, error) {
					if strings.Contains(rawURL, "/drm/") {
						return []byte("#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://drm\"\n"), "application/vnd.apple.mpegurl", nil
					}
					return []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=12000000,RESOLUTION=3840x2160\n2160p.m3u8\n"), "application/vnd.apple.mpegurl", nil
				},
			},
			IdleTick: time.Hour,
		})
	} else {
		bmgr = browser.NewManager(cfg, nil, nil, &browser.Options{
			Transport: browser.Transport{
				FetchVersion: func(_ context.Context, _ int) (browser.VersionInfo, error) {
					return browser.VersionInfo{}, browser.ErrBrowserDown
				},
			},
			FindBinary: func(_ string) (string, error) { return "", browser.ErrNoBrowser },
			IdleTick:   time.Hour,
		})
	}
	t.Cleanup(func() { bmgr.StopAll() })

	tvProf := config.BuildTVProfile(cfg)
	reg := playback.NewRegistry(nil)
	res := playback.NewResolver(cfg, tvProf, nil, nil)
	sup := execx.New(nil)
	hlsProxy := hls.New(cfg, nil, reg, sup, nil, filepath.Join(dir, "cache"))
	netMgr := orcnet.NewManager(cfg, st, nil, nil)

	srv := New(&Deps{
		Cfg:      cfg,
		Store:    st,
		Registry: reg,
		Resolver: res,
		HLS:      hlsProxy,
		Net:      netMgr,
		Browser:  bmgr,
		TV:       tvProf,
	})
	return srv, netMgr
}

func doBrowserReq(srv *Server, method, path, body string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "192.168.1.60:51000"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	return rec
}

func TestBrowserRoutesOpenInspectInputWindowReloadClose(t *testing.T) {
	srv, _ := newBrowserTestServer(t, true)

	// 1. Некорректный URL -> 400 BAD_REQUEST.
	bad := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/open", `{"url":"javascript:alert(1)"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("ожидался 400 на javascript: URL, получено %d (%s)", bad.Code, bad.Body.String())
	}

	// 2. Открытие валидной страницы -> 200 + browserId.
	openRec := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/open", `{"url":"https://cinema.example.test/hls"}`)
	if openRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/browser/open: код %d (%s)", openRec.Code, openRec.Body.String())
	}
	var opened BrowserTabDTO
	if err := json.Unmarshal(openRec.Body.Bytes(), &opened); err != nil {
		t.Fatalf("unmarshal BrowserTabDTO: %v", err)
	}
	if opened.BrowserID == "" || opened.ID != opened.BrowserID {
		t.Fatalf("ожидался непустой browserId, получено: %+v", opened)
	}

	// Ждём асинхронного извлечения потока в мок-соединении.
	var state BrowserTabDTO
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		getRec := doBrowserReq(srv, http.MethodGet, "/api/v1/browser/"+opened.BrowserID, "")
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/browser/%s: код %d", opened.BrowserID, getRec.Code)
		}
		_ = json.Unmarshal(getRec.Body.Bytes(), &state)
		if state.Extraction.State == "ready" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if state.Extraction.State != "ready" || state.Extraction.Quality != "2160p" {
		t.Fatalf("ожидалось извлечение 2160p потока, получено: %+v", state.Extraction)
	}

	// 3. Слепой ввод и переключение окна.
	inRec := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/"+opened.BrowserID+"/input", `{"type":"mouse","x":100,"y":200}`)
	if inRec.Code != http.StatusNoContent {
		t.Fatalf("POST input: код %d (%s)", inRec.Code, inRec.Body.String())
	}
	winRec := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/"+opened.BrowserID+"/window", `{"mode":"show"}`)
	if winRec.Code != http.StatusNoContent {
		t.Fatalf("POST window show: код %d (%s)", winRec.Code, winRec.Body.String())
	}

	// 4. Перезагрузка расширений.
	extRec := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/"+opened.BrowserID+"/reload-extensions", "")
	if extRec.Code != http.StatusOK {
		t.Fatalf("POST reload-extensions: код %d (%s)", extRec.Code, extRec.Body.String())
	}

	// 5. Лимит вкладок maxTabs=2 -> третья даёт 409 CONFLICT.
	open2 := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/open", `{"url":"https://cinema.example.test/second"}`)
	if open2.Code != http.StatusOK {
		t.Fatalf("вторая вкладка должна открыться, получено %d", open2.Code)
	}
	open3 := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/open", `{"url":"https://cinema.example.test/third"}`)
	if open3.Code != http.StatusConflict {
		t.Fatalf("третья вкладка при maxTabs=2 должна давать 409 CONFLICT, получено %d (%s)", open3.Code, open3.Body.String())
	}

	// 6. Закрытие вкладки -> 204, повторный GET -> 404.
	delRec := doBrowserReq(srv, http.MethodDelete, "/api/v1/browser/"+opened.BrowserID, "")
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE вкладки: код %d", delRec.Code)
	}
	missingRec := doBrowserReq(srv, http.MethodGet, "/api/v1/browser/"+opened.BrowserID, "")
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("ожидался 404 после закрытия вкладки, получено %d", missingRec.Code)
	}
}

func TestBrowserNoBinaryReturnsUpstreamDown(t *testing.T) {
	srv, _ := newBrowserTestServer(t, false)
	rec := doBrowserReq(srv, http.MethodPost, "/api/v1/browser/open", `{"url":"https://cinema.example.test/hls"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ожидался 503 UPSTREAM_DOWN без браузера, получено %d (%s)", rec.Code, rec.Body.String())
	}
	var env errorResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error.Code != CodeUpstreamDown {
		t.Fatalf("ожидался код UPSTREAM_DOWN, получено %+v", env.Error)
	}
}

func TestPlayOnlineDRMTimeoutAndKillSwitch(t *testing.T) {
	srv, netMgr := newBrowserTestServer(t, true)

	// 1. DRM-источник -> 409 DRM_PROTECTED.
	drmRec := doBrowserReq(srv, http.MethodPost, "/api/v1/play", `{"source":{"type":"online","url":"https://cinema.example.test/drm"}}`)
	if drmRec.Code != http.StatusConflict {
		t.Fatalf("ожидался 409 на DRM-источник, получено %d (%s)", drmRec.Code, drmRec.Body.String())
	}
	var drmErr errorResponse
	_ = json.Unmarshal(drmRec.Body.Bytes(), &drmErr)
	if drmErr.Error.Code != CodeDRMProtected {
		t.Fatalf("ожидался код DRM_PROTECTED, получено %+v", drmErr.Error)
	}

	// 2. Страница без потока -> 424 SOURCE_NOT_READY по таймауту сниффинга (1 с).
	emptyRec := doBrowserReq(srv, http.MethodPost, "/api/v1/play", `{"source":{"type":"online","url":"https://cinema.example.test/empty"}}`)
	if emptyRec.Code != http.StatusFailedDependency {
		t.Fatalf("ожидался 424 SOURCE_NOT_READY при таймауте сниффинга, получено %d (%s)", emptyRec.Code, emptyRec.Body.String())
	}

	// 3. Сработавший kill-switch блокирует открытие онлайн-источников (503 NET_RULE_BLOCKED).
	netMgr.KillSwitch().Trip("тестовая авария ядра")
	ksRec := doBrowserReq(srv, http.MethodPost, "/api/v1/play", `{"source":{"type":"online","url":"https://cinema.example.test/hls"}}`)
	if ksRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ожидался 503 NET_RULE_BLOCKED при активном kill-switch, получено %d (%s)", ksRec.Code, ksRec.Body.String())
	}
	var ksErr errorResponse
	_ = json.Unmarshal(ksRec.Body.Bytes(), &ksErr)
	if ksErr.Error.Code != CodeNetRuleBlocked {
		t.Fatalf("ожидался код NET_RULE_BLOCKED, получено %+v", ksErr.Error)
	}
}
