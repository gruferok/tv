package net

import (
	"context"
	"io"
	stdnet "net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	"orc/internal/store"
)

// LANInterface описывает активный локальный IPv4-интерфейс ПК.
type LANInterface struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	CIDR string `json:"cidr"`
}

// Prober инкапсулирует сетевые и системные проверки, чтобы юнит-тесты
// подменяли их без реальных сокетов и внешних обращений.
type Prober struct {
	TCPProbe                func(ctx context.Context, addr string, timeout time.Duration) (time.Duration, error)
	DNSLookup               func(ctx context.Context, resolverAddr, host string, timeout time.Duration) ([]string, time.Duration, error)
	HTTPProbe               func(ctx context.Context, rawURL string, timeout time.Duration) (int, string, time.Duration, error)
	ReadInterfaceForwarding func() (state string, iface string)
	ListLANInterfaces       func() ([]LANInterface, error)
}

// DefaultProber возвращает боевую реализацию проверок с короткими таймаутами.
func DefaultProber() Prober {
	return Prober{
		TCPProbe: func(ctx context.Context, addr string, timeout time.Duration) (time.Duration, error) {
			if timeout <= 0 {
				timeout = 1500 * time.Millisecond
			}
			start := time.Now()
			d := stdnet.Dialer{Timeout: timeout}
			conn, err := d.DialContext(ctx, "tcp", addr)
			elapsed := time.Since(start)
			if err != nil {
				return elapsed, err
			}
			_ = conn.Close()
			return elapsed, nil
		},
		DNSLookup: func(ctx context.Context, resolverAddr, host string, timeout time.Duration) ([]string, time.Duration, error) {
			if timeout <= 0 {
				timeout = 1500 * time.Millisecond
			}
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			r := stdnet.DefaultResolver
			if strings.TrimSpace(resolverAddr) != "" {
				target := resolverAddr
				if _, _, err := stdnet.SplitHostPort(target); err != nil {
					target = stdnet.JoinHostPort(target, "53")
				}
				r = &stdnet.Resolver{
					PreferGo: true,
					Dial: func(dctx context.Context, network, _ string) (stdnet.Conn, error) {
						d := stdnet.Dialer{Timeout: timeout}
						return d.DialContext(dctx, network, target)
					},
				}
			}
			ips, err := r.LookupHost(cctx, host)
			return ips, time.Since(start), err
		},
		HTTPProbe: func(ctx context.Context, rawURL string, timeout time.Duration) (int, string, time.Duration, error) {
			if timeout <= 0 {
				timeout = 2 * time.Second
			}
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(cctx, http.MethodGet, rawURL, nil)
			if err != nil {
				return 0, "", 0, err
			}
			start := time.Now()
			cli := &http.Client{Timeout: timeout}
			resp, err := cli.Do(req)
			elapsed := time.Since(start)
			if err != nil {
				return 0, "", elapsed, err
			}
			defer func() { _ = resp.Body.Close() }()
			buf, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return resp.StatusCode, strings.TrimSpace(string(buf)), elapsed, nil
		},
		ReadInterfaceForwarding: readOSForwardingState,
		ListLANInterfaces:       discoverLANInterfaces,
	}
}

// DNSRuntimeStatus — состояние встроенного DNS-сервиса для /api/v1/net/status.
type DNSRuntimeStatus struct {
	Enabled      bool    `json:"enabled"`
	Listen       string  `json:"listen"`
	State        string  `json:"state"` // ok | error | disabled
	LastError    string  `json:"lastError,omitempty"`
	CacheEntries int     `json:"cacheEntries"`
	CacheHitRate float64 `json:"cacheHitRate"`
	Blocked24h   int64   `json:"blocked24h"`
	QueriesTotal int64   `json:"queriesTotal"`
}

// DNSStatusProvider позволяет читать статус internal/dns без циклических зависимостей.
type DNSStatusProvider interface {
	StatusSnapshot() DNSRuntimeStatus
}

// ForwardingStatus — статус системного форвардинга (только чтение, изменение запрещено docs/13).
type ForwardingStatus struct {
	State  string `json:"state"`  // disabled | enabled | unknown
	Policy string `json:"policy"` // read-only
}

// CoreDetail — подробности управляемого/внешнего прокси-контура.
type CoreDetail struct {
	Kind          string `json:"kind"`
	AutoStart     bool   `json:"autoStart"`
	State         string `json:"state"` // ok | degraded | down | disabled
	ProfilesCount int    `json:"profilesCount"`
}

// EndpointStatus — доступность ТВ или TorrServer.
type EndpointStatus struct {
	Addr      string `json:"addr,omitempty"`
	IP        string `json:"ip,omitempty"`
	Port      int    `json:"port,omitempty"`
	State     string `json:"state"` // ok | degraded | down | disabled
	Reachable bool   `json:"reachable"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
}

// DeliveryStatus — режим доставки интернет-трафика для ТВ без форвардинга Windows (docs/13 §6).
type DeliveryStatus struct {
	Mode      string `json:"mode"`                // direct | pc-proxy
	ProxyAddr string `json:"proxyAddr,omitempty"` // справочный host:port прокси на ПК
	Reachable *bool  `json:"reachable,omitempty"` // проверка доступности proxyAddr
	Hint      string `json:"hint,omitempty"`      // инструкция для пользователя ТВ
}

// NetStatus — ответ GET /api/v1/net/status (docs/08 §7.1 + совместимость с client/js/net.js).
type NetStatus struct {
	Mode         string           `json:"mode"`                 // direct | pc-proxy
	Core         string           `json:"core"`                 // строка для ТВ-клиента: ok|degraded|down|disabled
	Rules        int              `json:"rules"`                // число активных правил для ТВ-клиента
	VPNOutbounds int              `json:"vpnOutbounds"`         // число доступных прокси/VPN-выходов
	LastReload   string           `json:"lastReload,omitempty"` // RFC3339
	LANIf        string           `json:"lanIf,omitempty"`
	LANIPs       []string         `json:"lanIps"`
	LANSubnets   []string         `json:"lanSubnets"`
	Forwarding   ForwardingStatus `json:"forwarding"`
	CoreDetail   CoreDetail       `json:"coreDetail"`
	DNS          DNSRuntimeStatus `json:"dns"`
	TV           EndpointStatus   `json:"tv"`
	TorrServer   EndpointStatus   `json:"torrserver"`
	Delivery     DeliveryStatus   `json:"delivery"`
	KillSwitch   KillSwitchStatus `json:"killSwitch"`
}

// WhoAmIResponse — ответ GET /api/v1/net/whoami (docs/08 §7.4).
type WhoAmIResponse struct {
	IP         string            `json:"ip"`
	ExternalIP string            `json:"externalIp"`
	Role       string            `json:"role"` // tv | pc | lan-device | external
	Via        string            `json:"via"`  // loopback | direct | pc-proxy
	ServerTime string            `json:"serverTime"`
	Headers    map[string]string `json:"headers"`
}

// Manager координирует проверки сети, kill-switch и правила маршрутизации.
type Manager struct {
	cfg        *config.Config
	st         *store.Store
	lg         *log.Logger
	prober     Prober
	ks         *KillSwitch
	mu         sync.RWMutex
	dnsProv    DNSStatusProvider
	lastReload time.Time
	rulesHook  func() int
	matchHook  func(target string) (outbound, ruleID string)
}

// NewManager создаёт менеджер сетевого контура.
func NewManager(cfg *config.Config, st *store.Store, lg *log.Logger, prober *Prober) *Manager {
	p := DefaultProber()
	if prober != nil {
		if prober.TCPProbe != nil {
			p.TCPProbe = prober.TCPProbe
		}
		if prober.DNSLookup != nil {
			p.DNSLookup = prober.DNSLookup
		}
		if prober.HTTPProbe != nil {
			p.HTTPProbe = prober.HTTPProbe
		}
		if prober.ReadInterfaceForwarding != nil {
			p.ReadInterfaceForwarding = prober.ReadInterfaceForwarding
		}
		if prober.ListLANInterfaces != nil {
			p.ListLANInterfaces = prober.ListLANInterfaces
		}
	}
	snap := &config.Config{}
	if cfg != nil {
		snap = cfg.Snapshot()
	}
	ks := NewKillSwitch(snap.Core.KillSwitch.Enabled, snap.Core.KillSwitch.Action)
	m := &Manager{
		cfg:        cfg,
		st:         st,
		lg:         lg,
		prober:     p,
		ks:         ks,
		lastReload: time.Now().UTC(),
	}
	m.rulesHook = func() int {
		rs, err := m.loadRulesDisk()
		if err != nil {
			return 1
		}
		return countEnabledRules(rs)
	}
	m.matchHook = m.matchHostByRules
	return m
}

// KillSwitch возвращает управляемый внутренний kill-switch.
func (m *Manager) KillSwitch() *KillSwitch {
	if m == nil {
		return nil
	}
	return m.ks
}

// SetDNSProvider подключает источник рантайм-метрик встроенного DNS-сервера.
func (m *Manager) SetDNSProvider(p DNSStatusProvider) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.dnsProv = p
	m.mu.Unlock()
}

// SyncConfig обновляет параметры kill-switch и метку перезагрузки при PUT /api/v1/config.
func (m *Manager) SyncConfig(cfg *config.Config) {
	if m == nil || cfg == nil {
		return
	}
	snap := cfg.Snapshot()
	if snap == nil {
		return
	}
	m.ks.Configure(snap.Core.KillSwitch.Enabled, snap.Core.KillSwitch.Action)
	m.mu.Lock()
	m.lastReload = time.Now().UTC()
	m.mu.Unlock()
}

// ForwardingState возвращает наблюдаемое состояние IP-форвардинга ОС (только чтение).
func (m *Manager) ForwardingState() string {
	if m == nil || m.prober.ReadInterfaceForwarding == nil {
		return "unknown"
	}
	st, _ := m.prober.ReadInterfaceForwarding()
	if st == "" {
		return "unknown"
	}
	return st
}

// PrimaryLANIf возвращает имя основного LAN-интерфейса ПК.
func (m *Manager) PrimaryLANIf() string {
	if m == nil || m.prober.ListLANInterfaces == nil {
		return ""
	}
	ifs, err := m.prober.ListLANInterfaces()
	if err != nil || len(ifs) == 0 {
		return ""
	}
	return ifs[0].Name
}

// PrimaryLANIP возвращает основной IPv4-адрес ПК в домашней сети (для DNS orc.local и подсказок).
func (m *Manager) PrimaryLANIP() string {
	if m == nil || m.prober.ListLANInterfaces == nil {
		return ""
	}
	ifs, err := m.prober.ListLANInterfaces()
	if err != nil || len(ifs) == 0 {
		return ""
	}
	return ifs[0].IP
}

// CoreHealth вычисляет сводный статус прокси/ядра для /api/v1/health и /api/v1/net/status.
func (m *Manager) CoreHealth(ctx context.Context) string {
	if m == nil {
		return "unknown"
	}
	if m.ks.IsTripped() {
		return "down"
	}
	cfg := m.snapshotCfg()
	if cfg.Delivery.Mode == "pc-proxy" {
		if strings.TrimSpace(cfg.Delivery.ProxyAddr) == "" {
			return "degraded"
		}
		if _, err := m.prober.TCPProbe(ctx, cfg.Delivery.ProxyAddr, 500*time.Millisecond); err != nil {
			return "degraded"
		}
		return "ok"
	}
	if !cfg.Core.AutoStart {
		return "disabled"
	}
	binPath := cfg.Core.Binary
	if m.cfg != nil {
		binPath = m.cfg.Resolve(binPath)
	}
	if binPath == "" {
		return "disabled"
	}
	if _, err := os.Stat(binPath); err != nil {
		return "disabled"
	}
	return "ok"
}

// Status собирает полный снимок состояния сети (GET /api/v1/net/status).
func (m *Manager) Status(ctx context.Context, torrState string) NetStatus {
	cfg := m.snapshotCfg()
	ifs, _ := m.prober.ListLANInterfaces()
	lanIPs := make([]string, 0, len(ifs))
	lanSubnets := make([]string, 0, len(ifs))
	seenSub := map[string]bool{}
	lanIf := ""
	for i, it := range ifs {
		if i == 0 {
			lanIf = it.Name
		}
		if it.IP != "" {
			lanIPs = append(lanIPs, it.IP)
		}
		if it.CIDR != "" && !seenSub[it.CIDR] {
			seenSub[it.CIDR] = true
			lanSubnets = append(lanSubnets, it.CIDR)
		}
	}
	if len(lanSubnets) == 0 && len(cfg.DNS.AllowCIDR) > 0 {
		lanSubnets = append(lanSubnets, cfg.DNS.AllowCIDR...)
	}

	fwdState, fwdIf := m.prober.ReadInterfaceForwarding()
	if fwdState == "" {
		fwdState = "unknown"
	}
	if lanIf == "" && fwdIf != "" {
		lanIf = fwdIf
	}

	profilesCount := m.countVPNOutbounds(cfg)
	coreState := m.CoreHealth(ctx)
	dnsStatus := m.dnsSnapshot(cfg)

	tvStatus := EndpointStatus{
		IP:    cfg.TV.IP,
		Port:  cfg.TV.Port,
		State: "disabled",
	}
	if strings.TrimSpace(cfg.TV.IP) != "" {
		port := cfg.TV.Port
		if port <= 0 {
			port = 8001
		}
		addr := stdnet.JoinHostPort(strings.TrimSpace(cfg.TV.IP), itoaInt(port))
		tvStatus.Addr = addr
		if d, err := m.prober.TCPProbe(ctx, addr, 400*time.Millisecond); err == nil {
			tvStatus.State = "ok"
			tvStatus.Reachable = true
			tvStatus.LatencyMs = d.Milliseconds()
		} else {
			tvStatus.State = "down"
		}
	}

	if torrState == "" {
		torrState = "unknown"
	}
	torrStatus := EndpointStatus{
		Addr:      cfg.TorrServer.Addr,
		State:     torrState,
		Reachable: torrState == "ok",
	}

	delivery := m.buildDeliveryStatus(ctx, cfg, lanIPs)

	m.mu.RLock()
	lastReload := m.lastReload
	rulesHook := m.rulesHook
	m.mu.RUnlock()

	rulesCount := 1 // базовое обязательное правило LAN -> direct
	if rulesHook != nil {
		rulesCount = rulesHook()
	}

	mode := cfg.Delivery.Mode
	if mode == "" {
		mode = "direct"
	}

	return NetStatus{
		Mode:         mode,
		Core:         coreState,
		Rules:        rulesCount,
		VPNOutbounds: profilesCount,
		LastReload:   lastReload.Format(time.RFC3339),
		LANIf:        lanIf,
		LANIPs:       lanIPs,
		LANSubnets:   lanSubnets,
		Forwarding: ForwardingStatus{
			State:  fwdState,
			Policy: "read-only (docs/13: изменение параметров ОС запрещено)",
		},
		CoreDetail: CoreDetail{
			Kind:          cfg.Core.Kind,
			AutoStart:     cfg.Core.AutoStart,
			State:         coreState,
			ProfilesCount: profilesCount,
		},
		DNS:        dnsStatus,
		TV:         tvStatus,
		TorrServer: torrStatus,
		Delivery:   delivery,
		KillSwitch: m.ks.Snapshot(),
	}
}

// WhoAmI определяет адрес и роль вызывающего устройства в локальной сети (GET /api/v1/net/whoami).
func (m *Manager) WhoAmI(r *http.Request) WhoAmIResponse {
	cfg := m.snapshotCfg()
	ipStr := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := stdnet.SplitHostPort(ipStr); err == nil {
		ipStr = h
	}
	ip := stdnet.ParseIP(ipStr)

	ifs, _ := m.prober.ListLANInterfaces()
	pcIPs := map[string]bool{}
	for _, it := range ifs {
		pcIPs[it.IP] = true
	}

	role := "external"
	via := "direct"
	switch {
	case ip != nil && ip.IsLoopback():
		role = "pc"
		via = "loopback"
	case pcIPs[ipStr]:
		role = "pc"
		via = "direct"
	case cfg.TV.IP != "" && ipStr == strings.TrimSpace(cfg.TV.IP):
		role = "tv"
		if cfg.Delivery.Mode == "pc-proxy" {
			via = "pc-proxy"
		}
	case ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || inCIDRs(ip, cfg.DNS.AllowCIDR)):
		role = "lan-device"
		if cfg.Delivery.Mode == "pc-proxy" {
			via = "pc-proxy"
		}
	}

	headers := map[string]string{}
	keys := make([]string, 0, len(r.Header))
	for k := range r.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		low := strings.ToLower(k)
		if low == "authorization" || low == "cookie" || low == "set-cookie" || strings.Contains(low, "token") || strings.Contains(low, "secret") {
			headers[k] = "***"
			continue
		}
		headers[k] = strings.Join(r.Header.Values(k), ", ")
	}

	return WhoAmIResponse{
		IP:         ipStr,
		ExternalIP: ipStr,
		Role:       role,
		Via:        via,
		ServerTime: time.Now().UTC().Format(time.RFC3339),
		Headers:    headers,
	}
}

func (m *Manager) buildDeliveryStatus(ctx context.Context, cfg *config.Config, lanIPs []string) DeliveryStatus {
	mode := cfg.Delivery.Mode
	if mode == "" {
		mode = "direct"
	}
	proxyAddr := strings.TrimSpace(cfg.Delivery.ProxyAddr)
	ds := DeliveryStatus{
		Mode:      mode,
		ProxyAddr: proxyAddr,
	}
	if mode != "pc-proxy" {
		return ds
	}
	displayAddr := proxyAddr
	if displayAddr == "" {
		host := "<IP-ПК>"
		if len(lanIPs) > 0 && lanIPs[0] != "" {
			host = lanIPs[0]
		}
		displayAddr = host + ":2080"
	} else {
		_, err := m.prober.TCPProbe(ctx, proxyAddr, 400*time.Millisecond)
		ok := err == nil
		ds.Reachable = &ok
	}
	ds.Hint = "Режим pc-proxy: пропишите HTTP-прокси " + displayAddr +
		" в настройках сети ТВ (docs/13 §6); системный IP-форвардинг Windows остаётся выключенным."
	return ds
}

func (m *Manager) dnsSnapshot(cfg *config.Config) DNSRuntimeStatus {
	m.mu.RLock()
	prov := m.dnsProv
	m.mu.RUnlock()
	if prov != nil {
		return prov.StatusSnapshot()
	}
	state := "disabled"
	if cfg.DNS.Enabled {
		state = "down"
	}
	return DNSRuntimeStatus{
		Enabled: cfg.DNS.Enabled,
		Listen:  cfg.DNS.Listen,
		State:   state,
	}
}

// DNSSnapshot возвращает быстрый снимок статуса DNS без сетевых проб (для /api/v1/health).
func (m *Manager) DNSSnapshot() DNSRuntimeStatus {
	return m.dnsSnapshot(m.snapshotCfg())
}

func (m *Manager) countVPNOutbounds(cfg *config.Config) int {
	count := 0
	if cfg.Delivery.Mode == "pc-proxy" && strings.TrimSpace(cfg.Delivery.ProxyAddr) != "" {
		count++
	}
	dir := cfg.Core.ProfilesDir
	if m.cfg != nil && dir != "" {
		dir = m.cfg.Resolve(dir)
	}
	if dir != "" {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
					count++
				}
			}
		}
	}
	return count
}

func (m *Manager) snapshotCfg() *config.Config {
	if m != nil && m.cfg != nil {
		if snap := m.cfg.Snapshot(); snap != nil {
			return snap
		}
	}
	return config.Default()
}

func readOSForwardingState() (string, string) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward")
		if err == nil {
			switch strings.TrimSpace(string(raw)) {
			case "1":
				return "enabled", ""
			case "0":
				return "disabled", ""
			}
		}
	}
	return "unknown", ""
}

func discoverLANInterfaces() ([]LANInterface, error) {
	ifaces, err := stdnet.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []LANInterface
	for _, iface := range ifaces {
		if iface.Flags&stdnet.FlagUp == 0 || iface.Flags&stdnet.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*stdnet.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || !v4.IsPrivate() {
				continue
			}
			ones, bits := ipNet.Mask.Size()
			cidr := ""
			if bits == 32 && ones > 0 {
				masked := v4.Mask(ipNet.Mask)
				cidr = masked.String() + "/" + itoaInt(ones)
			}
			out = append(out, LANInterface{
				Name: iface.Name,
				IP:   v4.String(),
				CIDR: cidr,
			})
		}
	}
	return out, nil
}

func inCIDRs(ip stdnet.IP, cidrs []string) bool {
	for _, raw := range cidrs {
		_, ipNet, err := stdnet.ParseCIDR(strings.TrimSpace(raw))
		if err == nil && ipNet.Contains(ip) {
			return true
		}
	}
	return false
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
