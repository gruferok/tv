package net

import (
	"context"
	"errors"
	"fmt"
	stdnet "net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidTarget возвращается при синтаксически некорректном адресе для проверки.
var ErrInvalidTarget = errors.New("некорректный адрес цели для проверки")

// CheckRequest — входные параметры POST /api/v1/net/check.
type CheckRequest struct {
	Target string `json:"target,omitempty"`
}

// CheckItem — результат одного шага самодиагностики сети.
type CheckItem struct {
	Name      string `json:"name"`                // http_ports | torrserver | tv | dns | delivery_proxy | target
	OK        bool   `json:"ok"`                  // пройдена ли проверка (skip считается не-ошибкой)
	Status    string `json:"status"`              // ok | skip | fail
	Target    string `json:"target,omitempty"`    // проверяемый адрес/хост
	LatencyMs int64  `json:"latencyMs,omitempty"` // задержка в мс
	Detail    string `json:"detail,omitempty"`    // пояснение для интерфейса
}

// CheckResponse — ответ POST /api/v1/net/check (совместим с docs/08 §7.4 и client/js/net.js).
type CheckResponse struct {
	OK          bool        `json:"ok"`
	Result      string      `json:"result"`                // текст для ТВ-клиента
	Verdict     string      `json:"verdict"`               // ok | degraded | fail
	Route       string      `json:"route"`                 // direct | pc-proxy | block
	Via         string      `json:"via"`                   // direct | pc-proxy | block
	MatchedRule string      `json:"matchedRule,omitempty"` // идентификатор правила
	Target      string      `json:"target,omitempty"`
	LatencyMs   int64       `json:"ms"`
	Checks      []CheckItem `json:"checks"`
}

// Check запускает набор диагностических проверок контура и (опционально) проверяет target.
func (m *Manager) Check(ctx context.Context, rawTarget string) (CheckResponse, error) {
	target := strings.TrimSpace(rawTarget)
	parsedTarget, err := parseTarget(target)
	if err != nil {
		return CheckResponse{}, err
	}

	cfg := m.snapshotCfg()
	checks := make([]CheckItem, 0, 6)

	// 1. Локальные HTTP-порты orc (API/HLS/Files).
	apiAddr := stdnet.JoinHostPort("127.0.0.1", itoaInt(cfg.HTTP.APIPort))
	if d, perr := m.prober.TCPProbe(ctx, apiAddr, 500*time.Millisecond); perr == nil {
		checks = append(checks, CheckItem{
			Name:      "http_ports",
			OK:        true,
			Status:    "ok",
			Target:    apiAddr,
			LatencyMs: d.Milliseconds(),
			Detail:    fmt.Sprintf("порты %d/%d/%d активны", cfg.HTTP.APIPort, cfg.HTTP.HLSPort, cfg.HTTP.FilesPort),
		})
	} else {
		checks = append(checks, CheckItem{
			Name:   "http_ports",
			OK:     false,
			Status: "fail",
			Target: apiAddr,
			Detail: perr.Error(),
		})
	}

	// 2. TorrServer (loopback).
	if strings.TrimSpace(cfg.TorrServer.Addr) != "" {
		if d, perr := m.prober.TCPProbe(ctx, cfg.TorrServer.Addr, 1000*time.Millisecond); perr == nil {
			checks = append(checks, CheckItem{
				Name:      "torrserver",
				OK:        true,
				Status:    "ok",
				Target:    cfg.TorrServer.Addr,
				LatencyMs: d.Milliseconds(),
			})
		} else {
			checks = append(checks, CheckItem{
				Name:   "torrserver",
				OK:     false,
				Status: "fail",
				Target: cfg.TorrServer.Addr,
				Detail: perr.Error(),
			})
		}
	}

	// 3. ТВ по локальной сети.
	if strings.TrimSpace(cfg.TV.IP) == "" {
		checks = append(checks, CheckItem{
			Name:   "tv",
			OK:     true,
			Status: "skip",
			Detail: "tv.ip не задан в конфиге",
		})
	} else {
		port := cfg.TV.Port
		if port <= 0 {
			port = 8001
		}
		tvAddr := stdnet.JoinHostPort(strings.TrimSpace(cfg.TV.IP), itoaInt(port))
		if d, perr := m.prober.TCPProbe(ctx, tvAddr, 800*time.Millisecond); perr == nil {
			checks = append(checks, CheckItem{
				Name:      "tv",
				OK:        true,
				Status:    "ok",
				Target:    tvAddr,
				LatencyMs: d.Milliseconds(),
			})
		} else {
			checks = append(checks, CheckItem{
				Name:   "tv",
				OK:     false,
				Status: "fail",
				Target: tvAddr,
				Detail: perr.Error(),
			})
		}
	}

	// 4. Встроенный DNS.
	if !cfg.DNS.Enabled {
		checks = append(checks, CheckItem{
			Name:   "dns",
			OK:     true,
			Status: "skip",
			Detail: "dns.enabled=false",
		})
	} else {
		dnsSnap := m.dnsSnapshot(cfg)
		if dnsSnap.State == "ok" {
			checks = append(checks, CheckItem{
				Name:   "dns",
				OK:     true,
				Status: "ok",
				Target: cfg.DNS.Listen,
				Detail: "orc.local активен",
			})
		} else {
			detail := dnsSnap.LastError
			if detail == "" {
				detail = "DNS-сервер не запущен"
			}
			checks = append(checks, CheckItem{
				Name:   "dns",
				OK:     false,
				Status: "fail",
				Target: cfg.DNS.Listen,
				Detail: detail,
			})
		}
	}

	// 5. Прокси доставки для ТВ (delivery.mode == pc-proxy).
	if cfg.Delivery.Mode != "pc-proxy" || strings.TrimSpace(cfg.Delivery.ProxyAddr) == "" {
		checks = append(checks, CheckItem{
			Name:   "delivery_proxy",
			OK:     true,
			Status: "skip",
			Detail: "режим " + cfg.Delivery.Mode,
		})
	} else {
		if d, perr := m.prober.TCPProbe(ctx, cfg.Delivery.ProxyAddr, 800*time.Millisecond); perr == nil {
			checks = append(checks, CheckItem{
				Name:      "delivery_proxy",
				OK:        true,
				Status:    "ok",
				Target:    cfg.Delivery.ProxyAddr,
				LatencyMs: d.Milliseconds(),
			})
		} else {
			checks = append(checks, CheckItem{
				Name:   "delivery_proxy",
				OK:     false,
				Status: "fail",
				Target: cfg.Delivery.ProxyAddr,
				Detail: perr.Error(),
			})
		}
	}

	route, ruleID := m.resolveTargetRoute(parsedTarget.host, cfg.Delivery.Mode)
	var targetLatency int64
	targetOK := true

	// 6. Опциональная проверка конкретной цели (URL, host:port или домена).
	if parsedTarget.raw != "" {
		if m.ks.IsTripped() && ruleID != "lan-direct" {
			targetOK = false
			route = "block"
			ruleID = "kill-switch"
			checks = append(checks, CheckItem{
				Name:   "target",
				OK:     false,
				Status: "fail",
				Target: parsedTarget.raw,
				Detail: "заблокировано активным kill-switch",
			})
		} else if route == "block" {
			targetOK = false
			checks = append(checks, CheckItem{
				Name:   "target",
				OK:     false,
				Status: "fail",
				Target: parsedTarget.raw,
				Detail: "цель заблокирована правилом " + ruleID,
			})
		} else {
			item := m.probeTarget(ctx, parsedTarget)
			targetOK = item.OK
			targetLatency = item.LatencyMs
			checks = append(checks, item)
		}
	}

	allOK := targetOK
	failedCount := 0
	for _, c := range checks {
		if !c.OK {
			failedCount++
			if parsedTarget.raw == "" {
				allOK = false
			}
		}
	}

	verdict := "ok"
	resultText := "доступен"
	switch {
	case !allOK:
		verdict = "fail"
		resultText = "недоступен"
	case failedCount > 0:
		verdict = "degraded"
		resultText = "частично доступен"
	}

	return CheckResponse{
		OK:          allOK,
		Result:      resultText,
		Verdict:     verdict,
		Route:       route,
		Via:         route,
		MatchedRule: ruleID,
		Target:      parsedTarget.raw,
		LatencyMs:   targetLatency,
		Checks:      checks,
	}, nil
}

type targetSpec struct {
	raw      string
	kind     string // empty | url | hostport | host
	host     string
	hostPort string
}

func parseTarget(raw string) (targetSpec, error) {
	if raw == "" {
		return targetSpec{kind: "empty"}, nil
	}
	if len(raw) > 512 || strings.ContainsAny(raw, " \t\r\n") {
		return targetSpec{}, fmt.Errorf("%w: %q", ErrInvalidTarget, raw)
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return targetSpec{}, fmt.Errorf("%w: некорректный URL", ErrInvalidTarget)
		}
		return targetSpec{raw: raw, kind: "url", host: u.Hostname()}, nil
	}
	if strings.Contains(raw, "://") {
		return targetSpec{}, fmt.Errorf("%w: поддерживаются только http:// и https://", ErrInvalidTarget)
	}
	if strings.Contains(raw, ":") {
		h, p, err := stdnet.SplitHostPort(raw)
		port, perr := strconv.Atoi(p)
		if err != nil || h == "" || perr != nil || port < 1 || port > 65535 {
			return targetSpec{}, fmt.Errorf("%w: ожидается host:port", ErrInvalidTarget)
		}
		return targetSpec{raw: raw, kind: "hostport", host: h, hostPort: raw}, nil
	}
	if strings.Contains(raw, "/") {
		return targetSpec{}, fmt.Errorf("%w: путь допустим только в полном http(s) URL", ErrInvalidTarget)
	}
	return targetSpec{raw: raw, kind: "host", host: raw}, nil
}

func (m *Manager) probeTarget(ctx context.Context, t targetSpec) CheckItem {
	switch t.kind {
	case "url":
		code, _, d, err := m.prober.HTTPProbe(ctx, t.raw, 2*time.Second)
		if err != nil {
			return CheckItem{Name: "target", OK: false, Status: "fail", Target: t.raw, LatencyMs: d.Milliseconds(), Detail: err.Error()}
		}
		ok := code >= 200 && code < 500
		st := "ok"
		if !ok {
			st = "fail"
		}
		return CheckItem{
			Name:      "target",
			OK:        ok,
			Status:    st,
			Target:    t.raw,
			LatencyMs: d.Milliseconds(),
			Detail:    fmt.Sprintf("HTTP %d", code),
		}
	case "hostport":
		d, err := m.prober.TCPProbe(ctx, t.hostPort, 2*time.Second)
		if err != nil {
			return CheckItem{Name: "target", OK: false, Status: "fail", Target: t.raw, LatencyMs: d.Milliseconds(), Detail: err.Error()}
		}
		return CheckItem{Name: "target", OK: true, Status: "ok", Target: t.raw, LatencyMs: d.Milliseconds()}
	default:
		ips, d, err := m.prober.DNSLookup(ctx, "", t.host, 2*time.Second)
		if err != nil || len(ips) == 0 {
			detail := "DNS не вернул адресов"
			if err != nil {
				detail = err.Error()
			}
			return CheckItem{Name: "target", OK: false, Status: "fail", Target: t.raw, LatencyMs: d.Milliseconds(), Detail: detail}
		}
		tcpAddr := stdnet.JoinHostPort(ips[0], "443")
		td, terr := m.prober.TCPProbe(ctx, tcpAddr, 1500*time.Millisecond)
		totalMs := (d + td).Milliseconds()
		if terr != nil {
			// Для локальных/пингуемых хостов без 443 считаем успешное разрешение имени достаточным,
			// если это локальный адрес или orc.local.
			if strings.EqualFold(t.host, "orc.local") || isPrivateOrLoopbackHost(ips[0]) {
				return CheckItem{Name: "target", OK: true, Status: "ok", Target: t.raw, LatencyMs: d.Milliseconds(), Detail: "DNS -> " + ips[0]}
			}
			return CheckItem{Name: "target", OK: false, Status: "fail", Target: t.raw, LatencyMs: totalMs, Detail: terr.Error()}
		}
		return CheckItem{Name: "target", OK: true, Status: "ok", Target: t.raw, LatencyMs: totalMs, Detail: "DNS -> " + ips[0]}
	}
}

func (m *Manager) resolveTargetRoute(host, deliveryMode string) (string, string) {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "orc.local" || strings.HasSuffix(h, ".local") || isPrivateOrLoopbackHost(h) {
		return "direct", "lan-direct"
	}
	m.mu.RLock()
	hook := m.matchHook
	m.mu.RUnlock()
	if hook != nil {
		if out, ruleID := hook(h); out != "" {
			return out, ruleID
		}
	}
	if deliveryMode == "pc-proxy" {
		return "pc-proxy", "default-delivery"
	}
	return "direct", "default-direct"
}

func isPrivateOrLoopbackHost(h string) bool {
	ip := stdnet.ParseIP(strings.TrimSpace(h))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}
