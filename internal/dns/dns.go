package dns

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	orcnet "orc/internal/net"
	"orc/internal/store"
)

// UpstreamFunc выполняет DNS-запрос к внешнему резолверу и возвращает сырой ответ.
type UpstreamFunc func(ctx context.Context, upstream string, rawQuery []byte) ([]byte, error)

// Options позволяет переопределить резолвер апстрима, часы и прослушиватели в тестах.
type Options struct {
	Upstream  UpstreamFunc
	Now       func() time.Time
	LANIPFunc func() string
	ListenUDP func(addr string) (net.PacketConn, error)
	ListenTCP func(addr string) (net.Listener, error)
}

// Server обслуживает DNS-запросы ТВ по UDP и TCP (RFC 1035).
type Server struct {
	cfg       *config.Config
	st        *store.Store
	lg        *log.Logger
	ks        *orcnet.KillSwitch
	lanIPFn   func() string
	upstream  UpstreamFunc
	listenUDP func(addr string) (net.PacketConn, error)
	listenTCP func(addr string) (net.Listener, error)
	cache     *responseCache

	mu        sync.RWMutex
	state     string // disabled | ok | error
	lastError string
	udpConn   net.PacketConn
	tcpLn     net.Listener
	wg        sync.WaitGroup

	queriesTotal atomic.Int64
	blockedTotal atomic.Int64
}

// NewServer создаёт встроенный DNS-сервер orc.
func NewServer(cfg *config.Config, st *store.Store, lg *log.Logger, ks *orcnet.KillSwitch, opts *Options) *Server {
	var nowFn func() time.Time
	upFn := defaultUpstreamExchange
	var lanFn func() string
	udpFn := func(addr string) (net.PacketConn, error) { return net.ListenPacket("udp", addr) }
	tcpFn := func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

	if opts != nil {
		if opts.Now != nil {
			nowFn = opts.Now
		}
		if opts.Upstream != nil {
			upFn = opts.Upstream
		}
		if opts.LANIPFunc != nil {
			lanFn = opts.LANIPFunc
		}
		if opts.ListenUDP != nil {
			udpFn = opts.ListenUDP
		}
		if opts.ListenTCP != nil {
			tcpFn = opts.ListenTCP
		}
	}

	initState := "disabled"
	if cfg != nil {
		if snap := cfg.Snapshot(); snap != nil && snap.DNS.Enabled {
			initState = "down"
		}
	}

	return &Server{
		cfg:       cfg,
		st:        st,
		lg:        lg,
		ks:        ks,
		lanIPFn:   lanFn,
		upstream:  upFn,
		listenUDP: udpFn,
		listenTCP: tcpFn,
		cache:     newResponseCache(2048, nowFn),
		state:     initState,
	}
}

// Start поднимает UDP и TCP слушатели на dns.listen (если dns.enabled == true).
// При ошибке привязки порта 53 сохраняет статус error/lastError и возвращает ошибку,
// не роняя основной процесс orc (docs/06 §9, P-24).
func (s *Server) Start(ctx context.Context) error {
	snap := s.snapshotCfg()
	if !snap.DNS.Enabled {
		s.mu.Lock()
		s.state = "disabled"
		s.lastError = ""
		s.mu.Unlock()
		return nil
	}

	addr := strings.TrimSpace(snap.DNS.Listen)
	if addr == "" {
		addr = "0.0.0.0:53"
	}

	udpConn, err := s.listenUDP(addr)
	if err != nil {
		s.recordBindError(ctx, addr, err)
		return err
	}
	tcpLn, err := s.listenTCP(addr)
	if err != nil {
		_ = udpConn.Close()
		s.recordBindError(ctx, addr, err)
		return err
	}

	s.mu.Lock()
	s.udpConn = udpConn
	s.tcpLn = tcpLn
	s.state = "ok"
	s.lastError = ""
	s.mu.Unlock()

	if s.lg != nil {
		s.lg.Info("DNS-сервис запущен", "listen", addr)
	}

	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.serveUDP(ctx, udpConn)
	}()
	go func() {
		defer s.wg.Done()
		s.serveTCP(ctx, tcpLn)
	}()
	return nil
}

// Stop закрывает слушатели UDP/TCP и дожидается завершения фоновых горутин.
func (s *Server) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	udp := s.udpConn
	tcp := s.tcpLn
	s.udpConn = nil
	s.tcpLn = nil
	if s.state == "ok" {
		s.state = "disabled"
	}
	s.mu.Unlock()

	if udp != nil {
		_ = udp.Close()
	}
	if tcp != nil {
		_ = tcp.Close()
	}
	s.wg.Wait()
}

// StatusSnapshot возвращает текущие метрики DNS для /api/v1/net/status и /api/v1/health.
func (s *Server) StatusSnapshot() orcnet.DNSRuntimeStatus {
	snap := s.snapshotCfg()
	s.mu.RLock()
	st := s.state
	lastErr := s.lastError
	s.mu.RUnlock()

	if !snap.DNS.Enabled && st != "ok" {
		st = "disabled"
	}
	entries, hitRate := s.cache.stats()
	return orcnet.DNSRuntimeStatus{
		Enabled:      snap.DNS.Enabled,
		Listen:       snap.DNS.Listen,
		State:        st,
		LastError:    lastErr,
		CacheEntries: entries,
		CacheHitRate: hitRate,
		Blocked24h:   s.blockedTotal.Load(),
		QueriesTotal: s.queriesTotal.Load(),
	}
}

// HandlePacket обрабатывает один сырой DNS-пакет от clientIP без сетевых сокетов.
func (s *Server) HandlePacket(ctx context.Context, clientIP net.IP, rawQuery []byte) []byte {
	q, err := ParseQuery(rawQuery)
	if err != nil {
		if len(rawQuery) >= headerLen {
			return BuildResponse(rawQuery, q, RCodeFormErr, false, nil)
		}
		return nil
	}

	snap := s.snapshotCfg()
	if !isClientAllowed(clientIP, snap.DNS.AllowCIDR) {
		return BuildResponse(rawQuery, q, RCodeRefused, false, nil)
	}

	s.queriesTotal.Add(1)
	if q.Opcode != 0 {
		return BuildResponse(rawQuery, q, RCodeNotImpl, false, nil)
	}

	qlow := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(q.Name), "."))

	// 1. Локальное имя orc.local (+ имя хоста ПК в домене .local).
	if s.isLocalName(qlow) {
		if q.QType == QTypeA {
			ip4 := s.resolveLocalIPv4()
			ans := []ARecord{{IPv4: ip4, TTL: 60}}
			s.logDNSRule(ctx, snap, clientIP, qlow, "orc-local", "direct")
			return BuildResponse(rawQuery, q, RCodeNoError, true, ans)
		}
		// Для AAAA и прочих типов на существующем локальном имени отдаём пустой NOERROR (NODATA),
		// чтобы клиент не обрывал параллельный A-запрос.
		return BuildResponse(rawQuery, q, RCodeNoError, true, nil)
	}

	// 2. Если сработал внутренний kill-switch — внешние имена не резолвим (защита от утечек).
	if s.ks != nil && s.ks.IsTripped() {
		s.logDNSRule(ctx, snap, clientIP, qlow, "kill-switch", "block")
		return BuildResponse(rawQuery, q, RCodeRefused, false, nil)
	}

	// 3. Фильтрация по dns.blocklist (суффиксы и метки категорий ads/telemetry).
	if matchesBlocklist(qlow, snap.DNS.Blocklist) {
		s.blockedTotal.Add(1)
		s.logDNSRule(ctx, snap, clientIP, qlow, "dns-blocklist", "block")
		return BuildResponse(rawQuery, q, RCodeNXDomain, true, nil)
	}

	// 4. Кэш ответов по (qname, qtype).
	if snap.DNS.CacheSec > 0 {
		if cached, ok := s.cache.get(qlow, q.QType, q.ID); ok {
			return cached
		}
	}

	// 5. Пересылка апстримам из dns.upstreams с таймаутом 2 с.
	for _, up := range snap.DNS.Upstreams {
		upAddr := strings.TrimSpace(up)
		if upAddr == "" {
			continue
		}
		uctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		resp, uerr := s.upstream(uctx, upAddr, rawQuery)
		cancel()
		if uerr != nil || len(resp) < headerLen {
			continue
		}
		if snap.DNS.CacheSec > 0 {
			if rc, ok := PacketRCode(resp); ok && (rc == RCodeNoError || rc == RCodeNXDomain) {
				ttl := ExtractCacheTTL(resp, snap.DNS.CacheSec)
				s.cache.put(qlow, q.QType, resp, ttl)
			}
		}
		s.logDNSRule(ctx, snap, clientIP, qlow, "dns-upstream", "direct")
		return RewriteTxID(resp, q.ID)
	}

	return BuildResponse(rawQuery, q, RCodeServFail, false, nil)
}

func (s *Server) serveUDP(ctx context.Context, conn net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		var clientIP net.IP
		if ua, ok := addr.(*net.UDPAddr); ok {
			clientIP = ua.IP
		} else if h, _, serr := net.SplitHostPort(addr.String()); serr == nil {
			clientIP = net.ParseIP(h)
		}
		resp := s.HandlePacket(ctx, clientIP, pkt)
		if len(resp) > 0 {
			_, _ = conn.WriteTo(resp, addr)
		}
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.handleTCPConn(ctx, conn)
	}
}

func (s *Server) handleTCPConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var clientIP net.IP
	if ta, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		clientIP = ta.IP
	} else if h, _, err := net.SplitHostPort(conn.RemoteAddr().String()); err == nil {
		clientIP = net.ParseIP(h)
	}

	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return
	}
	msgLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if msgLen <= 0 || msgLen > 16384 {
		return
	}
	query := make([]byte, msgLen)
	if _, err := io.ReadFull(conn, query); err != nil {
		return
	}
	resp := s.HandlePacket(ctx, clientIP, query)
	if len(resp) == 0 || len(resp) > 65535 {
		return
	}
	out := make([]byte, 2+len(resp))
	binary.BigEndian.PutUint16(out[0:2], uint16(len(resp)))
	copy(out[2:], resp)
	_, _ = conn.Write(out)
}

func (s *Server) recordBindError(ctx context.Context, addr string, err error) {
	s.mu.Lock()
	s.state = "error"
	s.lastError = err.Error()
	s.mu.Unlock()
	if s.lg != nil {
		s.lg.Warn("не удалось занять порт DNS, orc продолжает работу без встроенного DNS",
			"listen", addr, "err", err.Error())
	}
	if s.st != nil && s.st.Net != nil {
		_ = s.st.Net.Event(ctx, "dns_error", "DNS не смог занять "+addr, err.Error())
	}
}

func (s *Server) isLocalName(qlow string) bool {
	if qlow == "orc.local" || strings.HasSuffix(qlow, ".orc.local") {
		return true
	}
	if hn, err := os.Hostname(); err == nil && hn != "" {
		hlow := strings.ToLower(strings.TrimSpace(hn))
		if qlow == hlow || qlow == hlow+".local" {
			return true
		}
	}
	return false
}

func (s *Server) resolveLocalIPv4() [4]byte {
	if s.lanIPFn != nil {
		if ipStr := strings.TrimSpace(s.lanIPFn()); ipStr != "" {
			if ip := net.ParseIP(ipStr); ip != nil {
				if v4 := ip.To4(); v4 != nil {
					return [4]byte{v4[0], v4[1], v4[2], v4[3]}
				}
			}
		}
	}
	return [4]byte{127, 0, 0, 1}
}

func (s *Server) logDNSRule(ctx context.Context, cfg *config.Config, clientIP net.IP, domain, ruleID, outbound string) {
	if s.st == nil || s.st.Net == nil || !cfg.Log.ConnectionsLog {
		return
	}
	ipStr := ""
	if clientIP != nil {
		ipStr = clientIP.String()
	}
	_ = s.st.Net.LogRules(ctx, []store.NetRuleLog{
		{
			ClientIP: ipStr,
			Domain:   domain,
			Port:     53,
			Protocol: "dns",
			RuleID:   ruleID,
			Outbound: outbound,
		},
	})
}

func (s *Server) snapshotCfg() *config.Config {
	if s != nil && s.cfg != nil {
		if snap := s.cfg.Snapshot(); snap != nil {
			return snap
		}
	}
	return config.Default()
}

func isClientAllowed(clientIP net.IP, cidrs []string) bool {
	if clientIP == nil {
		return false
	}
	if clientIP.IsLoopback() {
		return true
	}
	for _, raw := range cidrs {
		_, ipNet, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err == nil && ipNet.Contains(clientIP) {
			return true
		}
	}
	return false
}

func matchesBlocklist(qlow string, blocklist []string) bool {
	if qlow == "" {
		return false
	}
	labels := strings.Split(qlow, ".")
	for _, entry := range blocklist {
		pat := strings.ToLower(strings.Trim(strings.TrimSpace(entry), "."))
		if pat == "" {
			continue
		}
		if strings.Contains(pat, ".") {
			if qlow == pat || strings.HasSuffix(qlow, "."+pat) {
				return true
			}
			continue
		}
		// Однословный маркер (например "ads" или "telemetry" из дефолтного конфига):
		// сопоставляем целую метку домена, чтобы не резать легитимные слова вроде downloads.
		for _, lb := range labels {
			if lb == pat {
				return true
			}
		}
	}
	return false
}

func defaultUpstreamExchange(ctx context.Context, upstream string, rawQuery []byte) ([]byte, error) {
	target := upstream
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "53")
	}

	d := net.Dialer{Timeout: 2 * time.Second}
	udpConn, err := d.DialContext(ctx, "udp", target)
	if err == nil {
		if dl, ok := ctx.Deadline(); ok {
			_ = udpConn.SetDeadline(dl)
		} else {
			_ = udpConn.SetDeadline(time.Now().Add(2 * time.Second))
		}
		_, werr := udpConn.Write(rawQuery)
		buf := make([]byte, 4096)
		n, rerr := 0, werr
		if werr == nil {
			n, rerr = udpConn.Read(buf)
		}
		_ = udpConn.Close()
		if rerr == nil && n >= headerLen {
			resp := buf[:n]
			if !IsTruncated(resp) {
				return resp, nil
			}
		}
	}

	// Фолбэк на TCP при TC=1 или ошибке UDP.
	tcpConn, terr := d.DialContext(ctx, "tcp", target)
	if terr != nil {
		if err != nil {
			return nil, err
		}
		return nil, terr
	}
	defer func() { _ = tcpConn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = tcpConn.SetDeadline(dl)
	} else {
		_ = tcpConn.SetDeadline(time.Now().Add(2 * time.Second))
	}

	frame := make([]byte, 2+len(rawQuery))
	binary.BigEndian.PutUint16(frame[0:2], uint16(len(rawQuery)))
	copy(frame[2:], rawQuery)
	if _, err := tcpConn.Write(frame); err != nil {
		return nil, err
	}
	var lenBuf [2]byte
	if _, err := io.ReadFull(tcpConn, lenBuf[:]); err != nil {
		return nil, err
	}
	respLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if respLen < headerLen || respLen > 65535 {
		return nil, ErrMalformedPacket
	}
	resp := make([]byte, respLen)
	if _, err := io.ReadFull(tcpConn, resp); err != nil {
		return nil, err
	}
	return resp, nil
}
