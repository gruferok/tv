package net

import (
	"encoding/json"
	"errors"
	"fmt"
	stdnet "net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"orc/internal/config"
)

// ErrRulesValidation сигнализирует о нарушении инвариантов файла правил (400 VALIDATION_ERROR).
var ErrRulesValidation = errors.New("ошибка валидации правил маршрутизации")

// RuleGroup описывает логическую группу правил (docs/09 §6.3).
type RuleGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mode string `json:"mode"` // direct | vpn | proxy | block
}

// RuleMatch задаёт условие срабатывания правила.
type RuleMatch struct {
	Type  string `json:"type"`  // domain | domain_suffix | domain_keyword | rule_set | ip_cidr | ip_is_private | process_name | port | protocol
	Value string `json:"value"` // строковое значение условия
}

// Rule — одно правило маршрутизации трафика.
type Rule struct {
	ID       string    `json:"id"`
	Enabled  bool      `json:"enabled"`
	Group    string    `json:"group,omitempty"`
	Outbound string    `json:"outbound,omitempty"` // direct | vpn | proxy | block
	Locked   bool      `json:"locked,omitempty"`   // системное правило (lan-direct)
	Match    RuleMatch `json:"match"`
	Note     string    `json:"note,omitempty"`
}

// RulesDNSDefaults — политика DNS для правил (docs/09 §6.3).
type RulesDNSDefaults struct {
	Mode                  string `json:"mode,omitempty"` // split | direct
	VPNDomainsFollowRules bool   `json:"vpnDomainsFollowRules"`
}

// RulesDefaults — действия по умолчанию в rules.json.
type RulesDefaults struct {
	LAN     string            `json:"lan"`     // строго "direct"
	Unknown string            `json:"unknown"` // direct | vpn | proxy
	DNS     *RulesDNSDefaults `json:"dns,omitempty"`
}

// RulesExport — готовые тексты правил для вставки во внешний клиент (Throne/sing-box, mihomo).
type RulesExport struct {
	SingBox string         `json:"singbox"`
	Mihomo  string         `json:"mihomo"`
	Route   map[string]any `json:"route,omitempty"`
}

// RulesWarning — неблокирующее предупреждение валидатора правил.
type RulesWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RulesSet — корневой объект config/rules.json (GET/PUT /api/v1/net/rules).
type RulesSet struct {
	Version  int           `json:"version"`
	Groups   []RuleGroup   `json:"groups"`
	Rules    []Rule        `json:"rules"`
	Defaults RulesDefaults `json:"defaults"`
	Export   *RulesExport  `json:"export,omitempty"`
}

// RulesApplyResponse — ответ PUT /api/v1/net/rules (docs/08 §7.2).
type RulesApplyResponse struct {
	Applied       bool           `json:"applied"`
	CoreRestarted bool           `json:"coreRestarted"`
	Rules         int            `json:"rules"`
	Warnings      []RulesWarning `json:"warnings"`
	Export        *RulesExport   `json:"export,omitempty"`
}

// RulePreset — готовый шаблон правил для GET /api/v1/net/rules/presets.
type RulePreset struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	RulesSet    RulesSet `json:"rulesSet"`
}

// PresetsResponse — ответ GET /api/v1/net/rules/presets.
type PresetsResponse struct {
	Presets []RulePreset `json:"presets"`
}

// DefaultRulesSet возвращает безопасный базовый набор правил с неудаляемым LAN -> direct.
func DefaultRulesSet() RulesSet {
	return RulesSet{
		Version: 1,
		Groups: []RuleGroup{
			{ID: "lan", Name: "Локальная сеть ПК и ТВ", Mode: "direct"},
			{ID: "streaming", Name: "Онлайн-плееры и стриминг", Mode: "proxy"},
			{ID: "ads", Name: "Реклама и телеметрия", Mode: "block"},
		},
		Rules: []Rule{
			{
				ID:       "lan-direct",
				Enabled:  true,
				Group:    "lan",
				Outbound: "direct",
				Locked:   true,
				Match:    RuleMatch{Type: "ip_is_private", Value: "true"},
				Note:     "Локальная сеть ПК ↔ ТВ всегда напрямую (docs/13)",
			},
			{
				ID:       "orc-local",
				Enabled:  true,
				Group:    "lan",
				Outbound: "direct",
				Match:    RuleMatch{Type: "domain_suffix", Value: "orc.local"},
				Note:     "Локальный домен orc.local всегда напрямую",
			},
			{
				ID:      "ads-keyword",
				Enabled: true,
				Group:   "ads",
				Match:   RuleMatch{Type: "domain_keyword", Value: "telemetry"},
				Note:    "Блокировка телеметрии",
			},
		},
		Defaults: RulesDefaults{
			LAN:     "direct",
			Unknown: "direct",
			DNS: &RulesDNSDefaults{
				Mode:                  "split",
				VPNDomainsFollowRules: true,
			},
		},
	}
}

// BuiltinPresets возвращает предустановленные шаблоны без каких-либо мутаций ОС (P-22).
func BuiltinPresets() []RulePreset {
	lanSafe := DefaultRulesSet()
	lanSafe.Rules = lanSafe.Rules[:2]

	adsBlock := DefaultRulesSet()
	adsBlock.Rules = append(adsBlock.Rules,
		Rule{
			ID:      "samsung-ads",
			Enabled: true,
			Group:   "ads",
			Match:   RuleMatch{Type: "domain_suffix", Value: "samsungads.com"},
			Note:    "Рекламные баннеры штатной оболочки ТВ",
		},
		Rule{
			ID:      "ads-generic",
			Enabled: true,
			Group:   "ads",
			Match:   RuleMatch{Type: "domain_keyword", Value: "ads"},
			Note:    "Рекламные домены",
		},
	)

	browserProxy := DefaultRulesSet()
	browserProxy.Rules = append(browserProxy.Rules,
		Rule{
			ID:      "browser-chrome-proxy",
			Enabled: true,
			Group:   "streaming",
			Match:   RuleMatch{Type: "process_name", Value: "chrome.exe"},
			Note:    "Фоновый браузер orc через прокси ПК, LAN выше остаётся direct",
		},
	)

	torrentsDirect := DefaultRulesSet()
	torrentsDirect.Rules = append(torrentsDirect.Rules[:2],
		Rule{
			ID:       "torrserver-direct",
			Enabled:  true,
			Group:    "lan",
			Outbound: "direct",
			Match:    RuleMatch{Type: "process_name", Value: "torrserver.exe"},
			Note:     "TorrServer качает раздачи напрямую мимо прокси",
		},
		Rule{
			ID:       "orc-direct",
			Enabled:  true,
			Group:    "lan",
			Outbound: "direct",
			Match:    RuleMatch{Type: "process_name", Value: "orc.exe"},
			Note:     "Сервер orc отдаёт потоки в LAN напрямую",
		},
	)

	return []RulePreset{
		{
			ID:          "lan-safe",
			Name:        "Безопасный LAN (базовый)",
			Description: "Гарантирует прямой обмен ПК ↔ ТВ без участия прокси-туннеля (docs/13).",
			RulesSet:    lanSafe,
		},
		{
			ID:          "ads-telemetry-block",
			Name:        "Блок рекламы и телеметрии",
			Description: "Режет рекламные и телеметрические домены на уровне правил и DNS.",
			RulesSet:    adsBlock,
		},
		{
			ID:          "browser-via-proxy",
			Name:        "Фоновый браузер через прокси",
			Description: "Направляет chrome.exe через прокси ПК при жёстком приоритете LAN -> direct выше.",
			RulesSet:    browserProxy,
		},
		{
			ID:          "torrents-direct",
			Name:        "Торренты и потоки напрямую",
			Description: "Закрепляет процессы orc.exe и torrserver.exe в прямом канале.",
			RulesSet:    torrentsDirect,
		},
	}
}

// ValidateRulesSet проверяет схему и обязательный приоритет LAN -> direct.
func ValidateRulesSet(rs *RulesSet) ([]RulesWarning, error) {
	if rs == nil {
		return nil, fmt.Errorf("%w: пустой объект правил", ErrRulesValidation)
	}
	if rs.Version == 0 {
		rs.Version = 1
	}
	if rs.Version != 1 {
		return nil, fmt.Errorf("%w: поддерживается только version=1", ErrRulesValidation)
	}
	if strings.TrimSpace(rs.Defaults.LAN) == "" {
		rs.Defaults.LAN = "direct"
	}
	if rs.Defaults.LAN != "direct" {
		return nil, fmt.Errorf("%w: defaults.lan обязан быть \"direct\" (иначе поток на ТВ уйдёт в туннель)", ErrRulesValidation)
	}
	if strings.TrimSpace(rs.Defaults.Unknown) == "" {
		rs.Defaults.Unknown = "direct"
	}
	switch rs.Defaults.Unknown {
	case "direct", "vpn", "proxy":
	default:
		return nil, fmt.Errorf("%w: defaults.unknown должен быть direct, vpn или proxy", ErrRulesValidation)
	}

	groupModes := map[string]string{}
	for i := range rs.Groups {
		g := &rs.Groups[i]
		g.ID = strings.TrimSpace(g.ID)
		g.Mode = strings.ToLower(strings.TrimSpace(g.Mode))
		if g.ID == "" {
			return nil, fmt.Errorf("%w: пустой id группы правил", ErrRulesValidation)
		}
		if _, dup := groupModes[g.ID]; dup {
			return nil, fmt.Errorf("%w: дублирующийся id группы %q", ErrRulesValidation, g.ID)
		}
		switch g.Mode {
		case "direct", "vpn", "proxy", "block":
		default:
			return nil, fmt.Errorf("%w: группа %q имеет недопустимый mode %q", ErrRulesValidation, g.ID, g.Mode)
		}
		groupModes[g.ID] = g.Mode
	}

	seenRules := map[string]bool{}
	seenNonDirectBeforeLAN := false
	hasEnabledLANDirect := false
	domainModes := map[string]string{}
	warnings := make([]RulesWarning, 0)

	for i := range rs.Rules {
		r := &rs.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			return nil, fmt.Errorf("%w: пустой id у правила #%d", ErrRulesValidation, i+1)
		}
		if seenRules[r.ID] {
			return nil, fmt.Errorf("%w: дублирующийся id правила %q", ErrRulesValidation, r.ID)
		}
		seenRules[r.ID] = true

		eff := effectiveRuleOutbound(*r, groupModes)
		if eff == "" {
			return nil, fmt.Errorf("%w: правило %q ссылается на неизвестную группу %q или пустой outbound", ErrRulesValidation, r.ID, r.Group)
		}
		switch eff {
		case "direct", "vpn", "proxy", "block":
		default:
			return nil, fmt.Errorf("%w: правило %q имеет недопустимый выход %q", ErrRulesValidation, r.ID, eff)
		}

		mtype := strings.ToLower(strings.TrimSpace(r.Match.Type))
		mval := strings.TrimSpace(r.Match.Value)
		r.Match.Type = mtype
		r.Match.Value = mval
		if mval == "" {
			return nil, fmt.Errorf("%w: правило %q имеет пустое значение match.value", ErrRulesValidation, r.ID)
		}
		switch mtype {
		case "domain", "domain_suffix", "domain_keyword", "rule_set", "process_name", "protocol":
		case "ip_is_private":
			if mval != "true" && mval != "false" {
				return nil, fmt.Errorf("%w: правило %q: для ip_is_private ожидается \"true\" или \"false\"", ErrRulesValidation, r.ID)
			}
		case "ip_cidr":
			if _, _, err := stdnet.ParseCIDR(mval); err != nil {
				return nil, fmt.Errorf("%w: правило %q: некорректный CIDR %q", ErrRulesValidation, r.ID, mval)
			}
		case "port":
			p, err := strconv.Atoi(mval)
			if err != nil || p < 1 || p > 65535 {
				return nil, fmt.Errorf("%w: правило %q: порт %q вне диапазона 1..65535", ErrRulesValidation, r.ID, mval)
			}
		default:
			return nil, fmt.Errorf("%w: правило %q имеет неподдерживаемый match.type %q", ErrRulesValidation, r.ID, mtype)
		}

		isLANRule := r.ID == "lan-direct" || (mtype == "ip_is_private" && mval == "true")
		if isLANRule {
			if !r.Enabled {
				return nil, fmt.Errorf("%w: обязательное правило %q (LAN -> direct) нельзя выключать", ErrRulesValidation, r.ID)
			}
			if eff != "direct" {
				return nil, fmt.Errorf("%w: правило %q обязано вести в direct, получено %q", ErrRulesValidation, r.ID, eff)
			}
			if seenNonDirectBeforeLAN {
				return nil, fmt.Errorf("%w: правило %q (LAN -> direct) обязано стоять выше правил proxy/vpn/block", ErrRulesValidation, r.ID)
			}
			r.Locked = true
			hasEnabledLANDirect = true
		} else if r.Enabled && eff != "direct" {
			seenNonDirectBeforeLAN = true
		}

		if r.Enabled && (mtype == "domain" || mtype == "domain_suffix") {
			key := mtype + ":" + strings.ToLower(mval)
			if prev, ok := domainModes[key]; ok && prev != eff {
				warnings = append(warnings, RulesWarning{
					Code:    "DNS_VPN_OVERLAP",
					Message: fmt.Sprintf("Домен %s встречается с разными выходами (%s и %s) — сработает первое правило", mval, prev, eff),
				})
			} else {
				domainModes[key] = eff
			}
		}
	}

	if !hasEnabledLANDirect {
		return nil, fmt.Errorf("%w: отсутствует обязательное включённое правило lan-direct (ip_is_private -> direct)", ErrRulesValidation)
	}
	return warnings, nil
}

// GetRules читает rules.json с диска (или возвращает дефолтный набор, если файла ещё нет).
// При повреждении основного файла выполняется автоматический откат из .bak.
func (m *Manager) GetRules() (RulesSet, error) {
	rs, err := m.loadRulesDisk()
	if err != nil {
		return RulesSet{}, err
	}
	cfg := m.snapshotCfg()
	exp := BuildRulesExport(rs, cfg, m.PrimaryLANIP())
	rs.Export = &exp
	return rs, nil
}

// SaveRules валидирует и атомарно сохраняет rules.json (.bak + .tmp + rename с откатом).
func (m *Manager) SaveRules(rs RulesSet) (RulesApplyResponse, error) {
	warnings, err := ValidateRulesSet(&rs)
	if err != nil {
		return RulesApplyResponse{}, err
	}

	clean := rs
	clean.Export = nil
	payload, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return RulesApplyResponse{}, err
	}
	payload = append(payload, '\n')

	rulesPath := m.rulesFilePath()
	if rulesPath != "" {
		if err := atomicWriteWithBackup(rulesPath, payload); err != nil {
			return RulesApplyResponse{}, err
		}
	}

	cfg := m.snapshotCfg()
	exp := BuildRulesExport(clean, cfg, m.PrimaryLANIP())
	if corePath := m.coreConfigFilePath(); corePath != "" {
		routeJSON, merr := json.MarshalIndent(map[string]any{"route": exp.Route}, "", "  ")
		if merr == nil {
			_ = atomicWriteWithBackup(corePath, append(routeJSON, '\n'))
		}
	}

	m.mu.Lock()
	m.lastReload = time.Now().UTC()
	m.mu.Unlock()

	return RulesApplyResponse{
		Applied:       true,
		CoreRestarted: false,
		Rules:         countEnabledRules(clean),
		Warnings:      warnings,
		Export:        &exp,
	}, nil
}

// Presets возвращает список безопасных шаблонов правил.
func (m *Manager) Presets() PresetsResponse {
	cfg := m.snapshotCfg()
	lanIP := m.PrimaryLANIP()
	presets := BuiltinPresets()
	for i := range presets {
		exp := BuildRulesExport(presets[i].RulesSet, cfg, lanIP)
		presets[i].RulesSet.Export = &exp
	}
	return PresetsResponse{Presets: presets}
}

// BuildRulesExport формирует текстовые профили для Throne/sing-box и mihomo/Clash,
// а также актуальный блок route для sing-box 1.11+ без устаревших ключей (docs/09 §5, docs/13 §4).
func BuildRulesExport(rs RulesSet, cfg *config.Config, pcIP string) RulesExport {
	if cfg == nil {
		cfg = config.Default()
	}
	groupModes := map[string]string{}
	for _, g := range rs.Groups {
		groupModes[g.ID] = g.Mode
	}

	lanCIDR := "192.168.1.0/24"
	if len(cfg.DNS.AllowCIDR) > 0 && strings.TrimSpace(cfg.DNS.AllowCIDR[0]) != "" {
		lanCIDR = strings.TrimSpace(cfg.DNS.AllowCIDR[0])
	}
	tvIP := strings.TrimSpace(cfg.TV.IP)
	if tvIP == "" {
		tvIP = "192.168.1.60"
	}

	directLines := []string{
		"ip:10.0.0.0/8",
		"ip:172.16.0.0/12",
		"ip:" + lanCIDR,
		"ip:127.0.0.0/8",
		"ip:169.254.0.0/16",
		"ip:" + tvIP + "/32",
	}
	if pcIP != "" {
		directLines = append(directLines, "ip:"+pcIP+"/32")
	}
	directLines = append(directLines,
		"suffix:local",
		"suffix:orc.local",
		"processName:orc.exe",
		"processName:torrserver.exe",
		"processName:ffmpeg.exe",
	)
	blockLines := make([]string, 0)
	proxyLines := make([]string, 0)

	mihomoLines := []string{
		"# Сгенерировано orc (docs/13) — локальная сеть ПК и ТВ всегда DIRECT",
		"  - IP-CIDR," + lanCIDR + ",DIRECT,no-resolve",
		"  - IP-CIDR," + tvIP + "/32,DIRECT,no-resolve",
		"  - DOMAIN-SUFFIX,local,DIRECT",
		"  - DOMAIN-SUFFIX,orc.local,DIRECT",
		"  - PROCESS-NAME,orc.exe,DIRECT",
		"  - PROCESS-NAME,torrserver.exe,DIRECT",
		"  - PROCESS-NAME,ffmpeg.exe,DIRECT",
	}

	routeRules := []map[string]any{
		{"action": "sniff"},
		{"ip_is_private": true, "outbound": "direct"},
		{"domain_suffix": []string{"local", "orc.local"}, "outbound": "direct"},
	}

	for _, r := range rs.Rules {
		if !r.Enabled || r.ID == "lan-direct" || r.ID == "orc-local" {
			continue
		}
		eff := effectiveRuleOutbound(r, groupModes)
		outTag := eff
		if outTag == "vpn" {
			outTag = "proxy"
		}
		sbToken, mhToken, routeObj := renderRuleTokens(r.Match, outTag)
		if sbToken != "" {
			switch outTag {
			case "direct":
				directLines = append(directLines, sbToken)
			case "block":
				blockLines = append(blockLines, sbToken)
			default:
				proxyLines = append(proxyLines, sbToken)
			}
		}
		if mhToken != "" {
			mihomoLines = append(mihomoLines, "  - "+mhToken)
		}
		if routeObj != nil {
			routeRules = append(routeRules, routeObj)
		}
	}

	finalOut := rs.Defaults.Unknown
	if finalOut == "" {
		finalOut = "direct"
	}
	if finalOut == "vpn" {
		finalOut = "proxy"
	}
	if finalOut == "direct" {
		mihomoLines = append(mihomoLines, "  - MATCH,DIRECT")
	} else {
		mihomoLines = append(mihomoLines, "  - MATCH,PROXY")
	}

	var sb strings.Builder
	sb.WriteString("# Правила для Throne / sing-box (docs/13 §4)\n")
	if cfg.Delivery.Mode == "pc-proxy" {
		addr := cfg.Delivery.ProxyAddr
		if addr == "" {
			addr = "<IP-ПК>:2080"
		}
		sb.WriteString("# Режим доставки: pc-proxy (прокси для ТВ: " + addr + ", форвардинг ОС не трогается)\n")
	} else {
		sb.WriteString("# Режим доставки: direct (потоки ПК -> ТВ идут напрямую по LAN)\n")
	}
	sb.WriteString("--- Basic: Direct ---\n")
	sb.WriteString(strings.Join(directLines, "\n"))
	sb.WriteString("\n--- Basic: Block ---\n")
	if len(blockLines) > 0 {
		sb.WriteString(strings.Join(blockLines, "\n") + "\n")
	}
	sb.WriteString("--- Basic: Proxy ---\n")
	if len(proxyLines) > 0 {
		sb.WriteString(strings.Join(proxyLines, "\n") + "\n")
	}

	route := map[string]any{
		"rules":                 routeRules,
		"final":                 finalOut,
		"auto_detect_interface": true,
	}

	return RulesExport{
		SingBox: sb.String(),
		Mihomo:  "rules:\n" + strings.Join(mihomoLines, "\n") + "\n",
		Route:   route,
	}
}

func renderRuleTokens(m RuleMatch, outTag string) (string, string, map[string]any) {
	mhTarget := "DIRECT"
	switch outTag {
	case "block":
		mhTarget = "REJECT"
	case "proxy":
		mhTarget = "PROXY"
	}
	switch m.Type {
	case "domain":
		return "domain:" + m.Value, "DOMAIN," + m.Value + "," + mhTarget, map[string]any{"domain": []string{m.Value}, "outbound": outTag}
	case "domain_suffix":
		return "suffix:" + m.Value, "DOMAIN-SUFFIX," + m.Value + "," + mhTarget, map[string]any{"domain_suffix": []string{m.Value}, "outbound": outTag}
	case "domain_keyword":
		return "keyword:" + m.Value, "DOMAIN-KEYWORD," + m.Value + "," + mhTarget, map[string]any{"domain_keyword": []string{m.Value}, "outbound": outTag}
	case "ip_cidr":
		return "ip:" + m.Value, "IP-CIDR," + m.Value + "," + mhTarget + ",no-resolve", map[string]any{"ip_cidr": []string{m.Value}, "outbound": outTag}
	case "process_name":
		return "processName:" + m.Value, "PROCESS-NAME," + m.Value + "," + mhTarget, map[string]any{"process_name": []string{m.Value}, "outbound": outTag}
	case "rule_set":
		return "ruleset:" + m.Value, "", map[string]any{"rule_set": []string{m.Value}, "outbound": outTag}
	case "port":
		p, _ := strconv.Atoi(m.Value)
		return "", "DST-PORT," + m.Value + "," + mhTarget, map[string]any{"port": []int{p}, "outbound": outTag}
	case "protocol":
		return "", "", map[string]any{"protocol": []string{m.Value}, "outbound": outTag}
	}
	return "", "", nil
}

func (m *Manager) loadRulesDisk() (RulesSet, error) {
	rulesPath := m.rulesFilePath()
	if rulesPath == "" {
		return DefaultRulesSet(), nil
	}
	raw, err := os.ReadFile(rulesPath)
	if errors.Is(err, os.ErrNotExist) {
		exPath := filepath.Join(filepath.Dir(rulesPath), "rules.example.json")
		if exRaw, exErr := os.ReadFile(exPath); exErr == nil {
			var exRS RulesSet
			if json.Unmarshal(exRaw, &exRS) == nil {
				if _, verr := ValidateRulesSet(&exRS); verr == nil {
					return exRS, nil
				}
			}
		}
		return DefaultRulesSet(), nil
	}
	if err != nil {
		return RulesSet{}, err
	}
	var rs RulesSet
	if jerr := json.Unmarshal(raw, &rs); jerr == nil {
		if _, verr := ValidateRulesSet(&rs); verr == nil {
			return rs, nil
		}
	}
	// Повреждённый или невалидный основной файл: пробуем откатиться из .bak.
	bakPath := rulesPath + ".bak"
	if bakRaw, berr := os.ReadFile(bakPath); berr == nil {
		var bakRS RulesSet
		if json.Unmarshal(bakRaw, &bakRS) == nil {
			if _, verr := ValidateRulesSet(&bakRS); verr == nil {
				_ = os.WriteFile(rulesPath, bakRaw, 0o644)
				if m.lg != nil {
					m.lg.Warn("rules.json был повреждён и восстановлен из резервной копии", "path", rulesPath)
				}
				return bakRS, nil
			}
		}
	}
	if m.lg != nil {
		m.lg.Warn("rules.json повреждён, возвращён безопасный набор по умолчанию", "path", rulesPath)
	}
	return DefaultRulesSet(), nil
}

func (m *Manager) matchHostByRules(host string) (string, string) {
	rs, err := m.loadRulesDisk()
	if err != nil {
		return "", ""
	}
	groupModes := map[string]string{}
	for _, g := range rs.Groups {
		groupModes[g.ID] = g.Mode
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	ip := stdnet.ParseIP(h)
	for _, r := range rs.Rules {
		if !r.Enabled {
			continue
		}
		eff := effectiveRuleOutbound(r, groupModes)
		route := eff
		if eff == "vpn" || eff == "proxy" {
			route = "pc-proxy"
		}
		val := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Match.Value), "."))
		switch r.Match.Type {
		case "ip_is_private":
			if val == "true" && ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
				return route, r.ID
			}
		case "ip_cidr":
			if ip != nil {
				if _, netw, cerr := stdnet.ParseCIDR(val); cerr == nil && netw.Contains(ip) {
					return route, r.ID
				}
			}
		case "domain":
			if h == val {
				return route, r.ID
			}
		case "domain_suffix":
			if h == val || strings.HasSuffix(h, "."+val) {
				return route, r.ID
			}
		case "domain_keyword":
			if val != "" && strings.Contains(h, val) {
				return route, r.ID
			}
		}
	}
	if rs.Defaults.Unknown == "vpn" || rs.Defaults.Unknown == "proxy" {
		return "pc-proxy", "defaults.unknown"
	}
	return "", ""
}

func (m *Manager) rulesFilePath() string {
	if m == nil || m.cfg == nil {
		return ""
	}
	return m.cfg.RulesPath()
}

func (m *Manager) coreConfigFilePath() string {
	if m == nil || m.cfg == nil {
		return ""
	}
	return m.cfg.CoreConfigPath()
}

func effectiveRuleOutbound(r Rule, groupModes map[string]string) string {
	if out := strings.ToLower(strings.TrimSpace(r.Outbound)); out != "" {
		return out
	}
	if g := strings.TrimSpace(r.Group); g != "" {
		return groupModes[g]
	}
	return ""
}

func countEnabledRules(rs RulesSet) int {
	n := 0
	for _, r := range rs.Rules {
		if r.Enabled {
			n++
		}
	}
	return n
}

func atomicWriteWithBackup(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	bakPath := targetPath + ".bak"
	hadOriginal := false
	if prev, err := os.ReadFile(targetPath); err == nil {
		hadOriginal = true
		if berr := os.WriteFile(bakPath, prev, 0o644); berr != nil {
			return berr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tmpPath := targetPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		if hadOriginal {
			if prev, rerr := os.ReadFile(bakPath); rerr == nil {
				_ = os.WriteFile(targetPath, prev, 0o644)
			}
		}
		return err
	}
	return nil
}
