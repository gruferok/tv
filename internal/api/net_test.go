package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	orcnet "orc/internal/net"
	"orc/internal/store"
)

func newNetTestServer(t *testing.T) (*Server, *store.Store, *orcnet.Manager) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "orc.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	cfg.Auth.Disabled = true
	cfg.TV.IP = "192.168.1.60"
	cfg.Delivery.Mode = "pc-proxy"
	cfg.Delivery.ProxyAddr = "127.0.0.1:2080"

	prober := &orcnet.Prober{
		TCPProbe: func(_ context.Context, _ string, _ time.Duration) (time.Duration, error) {
			return time.Millisecond, nil
		},
		DNSLookup: func(_ context.Context, _, _ string, _ time.Duration) ([]string, time.Duration, error) {
			return []string{"127.0.0.1"}, time.Millisecond, nil
		},
		HTTPProbe: func(_ context.Context, _ string, _ time.Duration) (int, string, time.Duration, error) {
			return 200, "ok", 2 * time.Millisecond, nil
		},
		ReadInterfaceForwarding: func() (string, string) {
			return "disabled", "eth0"
		},
		ListLANInterfaces: func() ([]orcnet.LANInterface, error) {
			return []orcnet.LANInterface{{Name: "eth0", IP: "127.0.0.1", CIDR: "192.168.1.0/24"}}, nil
		},
	}
	mgr := orcnet.NewManager(cfg, st, nil, prober)
	srv := New(&Deps{
		Cfg:     cfg,
		Store:   st,
		Net:     mgr,
		Torrent: &healthEngine{},
	})
	return srv, st, mgr
}

func TestNetForwardingDisabled(t *testing.T) {
	srv, _, _ := newNetTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/net/forwarding", strings.NewReader(`{"enabled":true}`))
	req.RemoteAddr = "192.168.1.60:45000"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("POST /api/v1/net/forwarding: код %d, ожидался 501 (тело: %s)", rec.Code, rec.Body.String())
	}
	var env errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("разбор ошибки: %v", err)
	}
	if env.Error.Code != CodeForwardingDisabled || !strings.Contains(env.Error.Message, "docs/13") {
		t.Fatalf("неожиданный ответ политики форвардинга: %+v", env.Error)
	}
}

func TestNetStatusWhoAmICheckAndConnections(t *testing.T) {
	srv, st, mgr := newNetTestServer(t)

	// 1. GET /api/v1/net/status
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/net/status", nil)
	req.RemoteAddr = "192.168.1.60:45001"
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/net/status: код %d (%s)", rec.Code, rec.Body.String())
	}
	var ns orcnet.NetStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &ns); err != nil {
		t.Fatalf("unmarshal NetStatus: %v", err)
	}
	if ns.Mode != "pc-proxy" || ns.Core != "ok" || ns.Rules < 1 {
		t.Fatalf("неожиданный NetStatus: %+v", ns)
	}

	// 2. GET /api/v1/net/whoami с адреса ТВ
	recWho := httptest.NewRecorder()
	reqWho := httptest.NewRequest(http.MethodGet, "/api/v1/net/whoami", nil)
	reqWho.RemoteAddr = "192.168.1.60:45002"
	reqWho.Header.Set("Authorization", "Bearer topsecret")
	srv.handler.ServeHTTP(recWho, reqWho)
	if recWho.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/net/whoami: код %d", recWho.Code)
	}
	var who orcnet.WhoAmIResponse
	if err := json.Unmarshal(recWho.Body.Bytes(), &who); err != nil {
		t.Fatalf("unmarshal WhoAmI: %v", err)
	}
	if who.Role != "tv" || who.Via != "pc-proxy" || who.Headers["Authorization"] != "***" {
		t.Fatalf("неожиданный WhoAmI для ТВ: %+v", who)
	}

	// 3. POST /api/v1/net/check (с целью и с невалидной целью -> 400)
	recChk := httptest.NewRecorder()
	reqChk := httptest.NewRequest(http.MethodPost, "/api/v1/net/check", strings.NewReader(`{"target":"https://example.com"}`))
	reqChk.RemoteAddr = "192.168.1.60:45003"
	srv.handler.ServeHTTP(recChk, reqChk)
	if recChk.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/net/check: код %d (%s)", recChk.Code, recChk.Body.String())
	}

	recBadChk := httptest.NewRecorder()
	reqBadChk := httptest.NewRequest(http.MethodPost, "/api/v1/net/check", strings.NewReader(`{"target":"ftp://bad"}`))
	reqBadChk.RemoteAddr = "192.168.1.60:45004"
	srv.handler.ServeHTTP(recBadChk, reqBadChk)
	if recBadChk.Code != http.StatusBadRequest {
		t.Fatalf("некорректный target должен вернуть 400, получено %d", recBadChk.Code)
	}

	// 4. GET /api/v1/net/connections + фильтр по outbound
	err := st.Net.LogRules(context.Background(), []store.NetRuleLog{
		{ClientIP: "192.168.1.60", Domain: "ads.example", Protocol: "dns", RuleID: "blocklist", Outbound: "block"},
		{ClientIP: "192.168.1.60", Domain: "orc.local", Protocol: "dns", RuleID: "lan-direct", Outbound: "direct"},
	})
	if err != nil {
		t.Fatalf("LogRules: %v", err)
	}
	recConn := httptest.NewRecorder()
	reqConn := httptest.NewRequest(http.MethodGet, "/api/v1/net/connections?filter=block&limit=10", nil)
	reqConn.RemoteAddr = "192.168.1.60:45005"
	srv.handler.ServeHTTP(recConn, reqConn)
	if recConn.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/net/connections: код %d", recConn.Code)
	}
	var conns NetConnectionsResponse
	if err := json.Unmarshal(recConn.Body.Bytes(), &conns); err != nil {
		t.Fatalf("unmarshal connections: %v", err)
	}
	if conns.Total != 1 || conns.Items[0].Domain != "ads.example" {
		t.Fatalf("фильтр connections вернул неожиданный список: %+v", conns)
	}

	// 5. Отражение kill-switch в /api/v1/health
	mgr.KillSwitch().Trip("тестовая авария")
	recHealth := getHealth(srv, "192.168.1.60:45006")
	if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), `"tripped"`) {
		t.Fatalf("ожидалось состояние tripped в /api/v1/health: код=%d тело=%s", recHealth.Code, recHealth.Body.String())
	}
}

func TestNetRulesGetPutAndPresetsEndpoints(t *testing.T) {
	srv, _, _ := newNetTestServer(t)

	// 1. GET /api/v1/net/rules
	recGet := httptest.NewRecorder()
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/net/rules", nil)
	reqGet.RemoteAddr = "192.168.1.60:46001"
	srv.handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/net/rules: код %d (%s)", recGet.Code, recGet.Body.String())
	}
	var initial orcnet.RulesSet
	if err := json.Unmarshal(recGet.Body.Bytes(), &initial); err != nil {
		t.Fatalf("unmarshal RulesSet: %v", err)
	}
	if len(initial.Rules) == 0 || initial.Rules[0].ID != "lan-direct" || initial.Export == nil {
		t.Fatalf("неожиданный дефолтный RulesSet: %+v", initial)
	}

	// 2. GET /api/v1/net/rules/presets
	recPre := httptest.NewRecorder()
	reqPre := httptest.NewRequest(http.MethodGet, "/api/v1/net/rules/presets", nil)
	reqPre.RemoteAddr = "192.168.1.60:46002"
	srv.handler.ServeHTTP(recPre, reqPre)
	if recPre.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/net/rules/presets: код %d", recPre.Code)
	}
	var presets orcnet.PresetsResponse
	if err := json.Unmarshal(recPre.Body.Bytes(), &presets); err != nil {
		t.Fatalf("unmarshal PresetsResponse: %v", err)
	}
	if len(presets.Presets) < 3 {
		t.Fatalf("ожидались пресеты правил, получено %d", len(presets.Presets))
	}

	// 3. PUT /api/v1/net/rules без обязательного lan-direct -> 400 VALIDATION_ERROR
	badPayload := `{"version":1,"groups":[],"rules":[],"defaults":{"lan":"direct","unknown":"direct"}}`
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPut, "/api/v1/net/rules", strings.NewReader(badPayload))
	reqBad.RemoteAddr = "192.168.1.60:46003"
	srv.handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("PUT без lan-direct должен вернуть 400, получено %d (%s)", recBad.Code, recBad.Body.String())
	}
	var badEnv errorResponse
	if err := json.Unmarshal(recBad.Body.Bytes(), &badEnv); err != nil {
		t.Fatal(err)
	}
	if badEnv.Error.Code != CodeValidationError {
		t.Fatalf("ожидался код VALIDATION_ERROR, получено %+v", badEnv.Error)
	}

	// 4. PUT /api/v1/net/rules с валидным пресетом browser-via-proxy -> 200
	chosen := presets.Presets[2].RulesSet
	chosen.Export = nil
	validBody, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	recPut := httptest.NewRecorder()
	reqPut := httptest.NewRequest(http.MethodPut, "/api/v1/net/rules", strings.NewReader(string(validBody)))
	reqPut.RemoteAddr = "192.168.1.60:46004"
	srv.handler.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT валидного набора правил: код %d (%s)", recPut.Code, recPut.Body.String())
	}
	var applyResp orcnet.RulesApplyResponse
	if err := json.Unmarshal(recPut.Body.Bytes(), &applyResp); err != nil {
		t.Fatal(err)
	}
	if !applyResp.Applied || applyResp.Export == nil || !strings.Contains(applyResp.Export.SingBox, "chrome.exe") {
		t.Fatalf("неожиданный ответ PUT /api/v1/net/rules: %+v", applyResp)
	}
}

