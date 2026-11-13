package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/log"
)

// InputRequest описывает слепой ввод во вкладку со стороны панели (docs/08 §13).
type InputRequest struct {
	Type     string  `json:"type"` // mouse | key | text | scroll
	Action   string  `json:"action,omitempty"`
	X        float64 `json:"x,omitempty"`
	Y        float64 `json:"y,omitempty"`
	DeltaX   float64 `json:"deltaX,omitempty"`
	DeltaY   float64 `json:"deltaY,omitempty"`
	Key      string  `json:"key,omitempty"`
	Text     string  `json:"text,omitempty"`
	Selector string  `json:"selector,omitempty"`
}

// WindowRequest описывает переключение видимости окна Chrome для логина/капчи (docs/08 §13).
type WindowRequest struct {
	Mode   string `json:"mode"` // show | hide | visible | hidden
	X      *int   `json:"x,omitempty"`
	Y      *int   `json:"y,omitempty"`
	Width  *int   `json:"width,omitempty"`
	Height *int   `json:"height,omitempty"`
}

// TabSnapshot — потокобезопасный снимок вкладки для HTTP API.
type TabSnapshot struct {
	ID          string          `json:"browserId"`
	TargetID    string          `json:"targetId,omitempty"`
	URL         string          `json:"url"`
	Title       string          `json:"title"`
	DurationSec float64         `json:"durationSec,omitempty"`
	WindowMode  string          `json:"windowMode"` // hidden | visible
	Extraction  Extraction      `json:"extraction"`
	Extensions  []ExtensionInfo `json:"extensions"`
	Warnings    []string        `json:"warnings,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
}

type tabEntry struct {
	mu          sync.Mutex
	id          string
	targetID    string
	sessionID   string
	url         string
	title       string
	durationSec float64
	windowMode  string
	extraction  Extraction
	createdAt   time.Time
	updatedAt   time.Time
	unsub       func()
	notifyCh    chan struct{}
}

func (t *tabEntry) notifyLocked() {
	close(t.notifyCh)
	t.notifyCh = make(chan struct{})
}

func (t *tabEntry) snapshot(exts []ExtensionInfo, warnings []string) TabSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	cands := make([]StreamCandidate, len(t.extraction.Candidates))
	for i, c := range t.extraction.Candidates {
		cp := c
		if len(c.Cookies) > 0 {
			cp.Cookies = append([]CookieKV(nil), c.Cookies...)
		}
		cands[i] = cp
	}
	var best *StreamCandidate
	if t.extraction.Best != nil {
		b := *t.extraction.Best
		if len(b.Cookies) > 0 {
			b.Cookies = append([]CookieKV(nil), b.Cookies...)
		}
		best = &b
	}
	extCopy := make([]ExtensionInfo, len(exts))
	copy(extCopy, exts)
	var warnCopy []string
	if len(warnings) > 0 {
		warnCopy = append([]string(nil), warnings...)
	}
	return TabSnapshot{
		ID:          t.id,
		TargetID:    t.targetID,
		URL:         t.url,
		Title:       t.title,
		DurationSec: t.durationSec,
		WindowMode:  t.windowMode,
		Extraction: Extraction{
			State:      t.extraction.State,
			Best:       best,
			Candidates: cands,
			Quality:    t.extraction.Quality,
			Recipe:     t.extraction.Recipe,
			Error:      t.extraction.Error,
		},
		Extensions: extCopy,
		Warnings:   warnCopy,
		CreatedAt:  t.createdAt,
		UpdatedAt:  t.updatedAt,
	}
}

// Options настраивает инъектируемые зависимости Manager (транспорт, запуск процесса, часы).
type Options struct {
	Transport  Transport
	Starter    ProcessStarter
	FindBinary func(configured string) (string, error)
	Now        func() time.Time
	IdleTick   time.Duration
}

// Manager управляет фоновым процессом Chrome, CDP-сессией, расширениями и пулом вкладок.
type Manager struct {
	cfg *config.Config
	lg  *log.Logger

	tr       Transport
	starter  ProcessStarter
	findBin  func(string) (string, error)
	now      func() time.Time
	idleTick time.Duration

	seq atomic.Int64

	mu            sync.Mutex
	proc          ProcessHandle
	cdp           *CDPClient
	sniffer       *Sniffer
	snifferSig    string
	tabs          map[string]*tabEntry
	extReport     ReloadReport
	lastActive    time.Time
	restarts      int
	lastRestartAt time.Time
	lastCrashErr  string
	stopped       bool
	stopCh        chan struct{}
	stopOnce      sync.Once
}

// NewManager создаёт менеджер фонового браузера.
func NewManager(cfg *config.Config, sup *execx.Supervisor, lg *log.Logger, opts *Options) *Manager {
	tr := DefaultTransport()
	var starter ProcessStarter
	if sup != nil {
		starter = NewSupervisorStarter(sup)
	}
	findBin := FindBinary
	nowFn := func() time.Time { return time.Now().UTC() }
	idleTick := 5 * time.Second

	if opts != nil {
		if opts.Transport.FetchVersion != nil {
			tr.FetchVersion = opts.Transport.FetchVersion
		}
		if opts.Transport.DialWS != nil {
			tr.DialWS = opts.Transport.DialWS
		}
		if opts.Transport.FetchText != nil {
			tr.FetchText = opts.Transport.FetchText
		}
		if opts.Starter != nil {
			starter = opts.Starter
		}
		if opts.FindBinary != nil {
			findBin = opts.FindBinary
		}
		if opts.Now != nil {
			nowFn = opts.Now
		}
		if opts.IdleTick > 0 {
			idleTick = opts.IdleTick
		}
	}

	m := &Manager{
		cfg:        cfg,
		lg:         lg,
		tr:         tr,
		starter:    starter,
		findBin:    findBin,
		now:        nowFn,
		idleTick:   idleTick,
		tabs:       map[string]*tabEntry{},
		extReport:  ReloadReport{Loaded: []ExtensionInfo{}, Failed: []ExtensionFailure{}},
		lastActive: nowFn(),
		stopCh:     make(chan struct{}),
	}
	go m.idleLoop()
	return m
}

func (m *Manager) cfgSnapshot() *config.Config {
	if m.cfg == nil {
		return config.Default()
	}
	return m.cfg.Snapshot()
}

func (m *Manager) ensureSnifferLocked(patterns []string) (*Sniffer, error) {
	sig := strings.Join(patterns, "\x00")
	if m.sniffer != nil && m.snifferSig == sig {
		return m.sniffer, nil
	}
	sn, err := NewSniffer(patterns)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	m.sniffer = sn
	m.snifferSig = sig
	return sn, nil
}

// idleLoop автоматически гасит дочерний процесс браузера при простое дольше idleStopSec
// и нуле открытых вкладок (docs/14 P-10).
func (m *Manager) idleLoop() {
	ticker := time.NewTicker(m.idleTick)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.checkIdleStop()
		}
	}
}

func (m *Manager) checkIdleStop() {
	cfg := m.cfgSnapshot()
	idleDur := time.Duration(cfg.Browser.IdleStopSec) * time.Second
	if idleDur <= 0 {
		idleDur = 900 * time.Second
	}

	var toStop ProcessHandle
	var toClose *CDPClient

	m.mu.Lock()
	if !m.stopped && len(m.tabs) == 0 && (m.proc != nil || m.cdp != nil) {
		if m.now().Sub(m.lastActive) >= idleDur {
			toStop = m.proc
			toClose = m.cdp
			m.proc = nil
			m.cdp = nil
		}
	}
	m.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
	}
	if toStop != nil {
		_ = toStop.Stop(3 * time.Second)
		if m.lg != nil {
			m.lg.Info("фоновый браузер остановлен по таймауту простоя", "idleStopSec", cfg.Browser.IdleStopSec)
		}
	}
}

// ensureBrowser поднимает процесс браузера (если CDP на 127.0.0.1:<port> ещё не отвечает),
// подключает CDPClient и загружает распакованные MV3-расширения.
func (m *Manager) ensureBrowser(ctx context.Context, cfg *config.Config) (*CDPClient, *Sniffer, error) {
	if err := ValidateConfig(cfg.Browser); err != nil {
		return nil, nil, err
	}

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return nil, nil, ErrBrowserDown
	}
	sn, err := m.ensureSnifferLocked(cfg.Browser.SniffPatterns)
	if err != nil {
		m.mu.Unlock()
		return nil, nil, err
	}
	existingCDP := m.cdp
	m.mu.Unlock()

	if existingCDP != nil {
		select {
		case <-existingCDP.Done():
			m.mu.Lock()
			if m.cdp == existingCDP {
				m.cdp = nil
			}
			m.mu.Unlock()
		default:
			return existingCDP, sn, nil
		}
	}

	// 1. Пробуем подключиться к уже живому CDP на 127.0.0.1:<port> (включая tools/mock-cdp).
	if cdp, cerr := ConnectCDP(ctx, cfg.Browser.RemoteDebugPort, m.tr); cerr == nil {
		m.attachClient(ctx, cfg, cdp)
		return cdp, sn, nil
	}

	// 2. Иначе ищем бинарник Chrome/Edge и поднимаем управляемый процесс.
	binPath, berr := m.findBin(cfg.Browser.Binary)
	if berr != nil {
		return nil, nil, berr
	}
	if m.starter == nil {
		return nil, nil, ErrBrowserDown
	}

	profileDir := cfg.Resolve(cfg.Browser.ProfileDir)
	if mkErr := ensureDir(profileDir); mkErr != nil {
		return nil, nil, fmt.Errorf("%w: профиль браузера: %v", ErrBrowserDown, mkErr)
	}
	extDir := cfg.Resolve(cfg.Browser.ExtensionsDir)
	validExts, _, _ := ScanExtensions(extDir)
	extPaths := make([]string, 0, len(validExts))
	for _, e := range validExts {
		extPaths = append(extPaths, e.Path)
	}
	args, _ := BuildChromeArgs(cfg.Browser, profileDir, extPaths)

	proc, serr := m.starter.Start(ctx, execx.Cmd{
		Name:    "browser",
		Path:    binPath,
		Args:    args,
		Dir:     cfg.BaseDir(),
		LogPath: filepath.Join(cfg.Resolve(cfg.Log.Dir), "browser.log"),
	})
	if serr != nil {
		return nil, nil, fmt.Errorf("%w: запуск браузера: %v", ErrBrowserDown, serr)
	}

	// Ждём готовности порта CDP до 5 с.
	var cdp *CDPClient
	var lastErr error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cdp, lastErr = ConnectCDP(ctx, cfg.Browser.RemoteDebugPort, m.tr)
		if lastErr == nil {
			break
		}
		if !proc.Running() {
			break
		}
		select {
		case <-ctx.Done():
			_ = proc.Stop(2 * time.Second)
			return nil, nil, ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
	if cdp == nil {
		_ = proc.Stop(2 * time.Second)
		return nil, nil, fmt.Errorf("%w: CDP не ответил на 127.0.0.1:%d (%v)", ErrBrowserDown, cfg.Browser.RemoteDebugPort, lastErr)
	}

	m.mu.Lock()
	m.proc = proc
	m.mu.Unlock()

	m.attachClient(ctx, cfg, cdp)
	go m.watchProcess(proc)
	return cdp, sn, nil
}

func ensureDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}

func (m *Manager) attachClient(ctx context.Context, cfg *config.Config, cdp *CDPClient) {
	extDir := cfg.Resolve(cfg.Browser.ExtensionsDir)
	report := LoadExtensionsViaCDP(ctx, cdp, extDir, m.lg)

	cdp.Subscribe("", func(ev CDPEvent) {
		if ev.Method == "Target.detachedFromTarget" {
			var p struct {
				SessionID string `json:"sessionId"`
				TargetID  string `json:"targetId"`
			}
			if json.Unmarshal(ev.Params, &p) == nil {
				m.handleTargetDetached(p.SessionID, p.TargetID)
			}
		}
	})

	// В режиме user-session + offscreen дополнительно фиксируем окно за пределами экранов через CDP.
	if cfg.Browser.LaunchMode == "user-session" && cfg.Browser.Offscreen {
		_ = cdp.Call(ctx, "", "Browser.setWindowBounds", map[string]any{
			"windowId": 1,
			"bounds": map[string]any{
				"left":        offscreenX(cfg.Browser.WindowX),
				"top":         cfg.Browser.WindowY,
				"width":       cfg.Browser.WindowW,
				"height":      cfg.Browser.WindowH,
				"windowState": "normal",
			},
		}, nil)
	}

	m.mu.Lock()
	m.cdp = cdp
	m.extReport = report
	m.lastActive = m.now()
	m.mu.Unlock()
}

func offscreenX(x int) int {
	if x > -1000 && x < 1000 {
		return -3000
	}
	return x
}

func (m *Manager) handleTargetDetached(sessionID, targetID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, tab := range m.tabs {
		if (sessionID != "" && tab.sessionID == sessionID) || (targetID != "" && tab.targetID == targetID) {
			if tab.unsub != nil {
				tab.unsub()
			}
			delete(m.tabs, id)
			m.lastActive = m.now()
		}
	}
}

// watchProcess перезапускает упавший процесс браузера с backoff 1→20 с, пока остаются живые вкладки.
func (m *Manager) watchProcess(proc ProcessHandle) {
	<-proc.Done()
	m.mu.Lock()
	if m.stopped || m.proc != proc {
		m.mu.Unlock()
		return
	}
	m.proc = nil
	if m.cdp != nil {
		_ = m.cdp.Close()
		m.cdp = nil
	}
	needRestart := len(m.tabs) > 0
	m.mu.Unlock()

	if !needRestart {
		return
	}

	for attempt := 0; ; attempt++ {
		wait := WatchdogBackoff(attempt)
		select {
		case <-m.stopCh:
			return
		case <-time.After(wait):
		}
		m.mu.Lock()
		stillNeed := !m.stopped && len(m.tabs) > 0 && m.proc == nil
		m.mu.Unlock()
		if !stillNeed {
			return
		}
		cfg := m.cfgSnapshot()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		_, _, err := m.ensureBrowser(ctx, cfg)
		cancel()
		if err == nil {
			if m.lg != nil {
				m.lg.Info("фоновый браузер перезапущен watchdog'ом", "attempt", attempt+1)
			}
			return
		}
		if m.lg != nil {
			m.lg.Warn("попытка перезапуска фонового браузера не удалась", "attempt", attempt+1, "err", err.Error())
		}
	}
}

// Open открывает страницу в фоновом браузере и запускает сниффинг медиапотоков (POST /api/v1/browser/open).
func (m *Manager) Open(ctx context.Context, rawURL string) (TabSnapshot, error) {
	cleanURL, err := ValidateTargetURL(rawURL)
	if err != nil {
		return TabSnapshot{}, err
	}
	cfg := m.cfgSnapshot()

	m.mu.Lock()
	if len(m.tabs) >= cfg.Browser.MaxTabs {
		m.mu.Unlock()
		return TabSnapshot{}, fmt.Errorf("%w (maxTabs=%d)", ErrMaxTabsReached, cfg.Browser.MaxTabs)
	}
	m.mu.Unlock()

	cdp, sn, err := m.ensureBrowser(ctx, cfg)
	if err != nil {
		return TabSnapshot{}, err
	}

	recipes, _ := LoadRecipes(cfg.Resolve(cfg.Browser.RecipesPath))
	matchedRecipe := MatchRecipe(cleanURL, recipes)
	recipeID := "generic-html5"
	if matchedRecipe != nil && matchedRecipe.ID != "" {
		recipeID = matchedRecipe.ID
	}

	// Re-check maxTabs right before creating target to avoid TOCTOU under concurrency.
	m.mu.Lock()
	if len(m.tabs) >= cfg.Browser.MaxTabs {
		m.mu.Unlock()
		return TabSnapshot{}, fmt.Errorf("%w (maxTabs=%d)", ErrMaxTabsReached, cfg.Browser.MaxTabs)
	}
	tabID := "b_" + strconv.FormatInt(m.seq.Add(1), 10)
	now := m.now()
	entry := &tabEntry{
		id:         tabID,
		url:        cleanURL,
		title:      cleanURL,
		windowMode: "hidden",
		extraction: Extraction{
			State:      "pending",
			Candidates: []StreamCandidate{},
			Recipe:     recipeID,
		},
		createdAt: now,
		updatedAt: now,
		notifyCh:  make(chan struct{}),
	}
	if matchedRecipe != nil && matchedRecipe.DRM {
		entry.extraction.State = "drm"
		entry.extraction.Error = ErrDRMProtected.Error()
	}
	m.tabs[tabID] = entry
	m.lastActive = now
	m.mu.Unlock()

	targetID, sessionID, err := cdp.CreateAndAttach(ctx, "about:blank")
	if err != nil {
		m.mu.Lock()
		delete(m.tabs, tabID)
		m.mu.Unlock()
		return TabSnapshot{}, fmt.Errorf("%w: создание вкладки: %v", ErrBrowserDown, err)
	}

	entry.mu.Lock()
	entry.targetID = targetID
	entry.sessionID = sessionID
	entry.mu.Unlock()

	unsub := cdp.Subscribe(sessionID, func(ev CDPEvent) {
		m.onTabEvent(cdp, sn, entry, ev)
	})
	entry.mu.Lock()
	entry.unsub = unsub
	entry.mu.Unlock()

	_ = cdp.Call(ctx, sessionID, "Page.enable", map[string]any{}, nil)
	_ = cdp.Call(ctx, sessionID, "Network.enable", map[string]any{}, nil)
	if err := cdp.Call(ctx, sessionID, "Page.navigate", map[string]any{"url": cleanURL}, nil); err != nil {
		unsub()
		_ = cdp.CloseTarget(ctx, targetID)
		m.mu.Lock()
		delete(m.tabs, tabID)
		m.mu.Unlock()
		return TabSnapshot{}, fmt.Errorf("%w: навигация на страницу: %v", ErrBrowserDown, err)
	}

	// Фоновый опрос DOM/метаданных и авто-Play по рецепту.
	go m.probePageMetadata(cdp, sn, entry, matchedRecipe)

	m.mu.Lock()
	exts := m.extReport.Loaded
	warns := m.extReport.Warnings
	m.mu.Unlock()

	return entry.snapshot(exts, warns), nil
}

func (m *Manager) onTabEvent(cdp *CDPClient, sn *Sniffer, entry *tabEntry, ev CDPEvent) {
	switch ev.Method {
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				URL string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Frame.URL != "" && p.Frame.URL != "about:blank" {
			entry.mu.Lock()
			entry.url = p.Frame.URL
			entry.updatedAt = m.now()
			entry.mu.Unlock()
		}
	case "Network.responseReceived":
		var p struct {
			Response struct {
				URL            string            `json:"url"`
				MimeType       string            `json:"mimeType"`
				RequestHeaders map[string]string `json:"requestHeaders"`
			} `json:"response"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.Response.URL == "" {
			return
		}
		referer := headerValueCI(p.Response.RequestHeaders, "Referer")
		if referer == "" {
			entry.mu.Lock()
			referer = entry.url
			entry.mu.Unlock()
		}
		ua := headerValueCI(p.Response.RequestHeaders, "User-Agent")
		if ua == "" {
			ua = cdp.Version().UserAgent
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cookies := m.fetchTabCookies(ctx, cdp, entry.sessionID)
		cand, cerr := sn.InspectCandidate(ctx, p.Response.URL, p.Response.MimeType, referer, ua, cookies, m.tr)
		cancel()

		entry.mu.Lock()
		defer entry.mu.Unlock()
		if errors.Is(cerr, ErrDRMProtected) {
			entry.extraction.State = "drm"
			entry.extraction.Error = ErrDRMProtected.Error()
			entry.updatedAt = m.now()
			entry.notifyLocked()
			return
		}
		if cerr != nil || cand == nil {
			return
		}
		m.recordCandidateLocked(entry, *cand)
	}
}

func (m *Manager) recordCandidateLocked(entry *tabEntry, cand StreamCandidate) {
	for _, existing := range entry.extraction.Candidates {
		if existing.URL == cand.URL {
			return
		}
	}
	entry.extraction.Candidates = append(entry.extraction.Candidates, cand)
	if entry.extraction.Best == nil || cand.Bandwidth >= entry.extraction.Best.Bandwidth {
		best := cand
		entry.extraction.Best = &best
		entry.extraction.Quality = best.Quality
	}
	if entry.extraction.State != "drm" {
		entry.extraction.State = "ready"
		entry.extraction.Error = ""
	}
	entry.updatedAt = m.now()
	entry.notifyLocked()
}

func (m *Manager) fetchTabCookies(ctx context.Context, cdp *CDPClient, sessionID string) []CookieKV {
	var res struct {
		Cookies []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Domain string `json:"domain"`
		} `json:"cookies"`
	}
	if err := cdp.Call(ctx, sessionID, "Network.getCookies", map[string]any{}, &res); err != nil {
		return nil
	}
	out := make([]CookieKV, 0, len(res.Cookies))
	for _, c := range res.Cookies {
		if c.Name != "" {
			out = append(out, CookieKV{Name: c.Name, Value: c.Value, Domain: c.Domain})
		}
	}
	return out
}

func (m *Manager) probePageMetadata(cdp *CDPClient, sn *Sniffer, entry *tabEntry, recipe *Recipe) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	entry.mu.Lock()
	sid := entry.sessionID
	pageURL := entry.url
	entry.mu.Unlock()

	if recipe != nil && recipe.PlayJS != "" {
		_ = cdp.Call(ctx, sid, "Runtime.evaluate", map[string]any{
			"expression":    recipe.PlayJS,
			"returnByValue": true,
		}, nil)
	}

	const probeExpr = `(function(){
		var v = document.querySelector('video');
		var drm = !!(v && v.mediaKeys);
		var title = (navigator.mediaSession && navigator.mediaSession.metadata && navigator.mediaSession.metadata.title) || document.title || '';
		var dur = (v && isFinite(v.duration) && v.duration > 0) ? v.duration : 0;
		var src = (v && v.currentSrc) ? v.currentSrc : '';
		return { title: title, duration: dur, drm: drm, currentSrc: src };
	})()`

	var evalRes struct {
		Result struct {
			Value struct {
				Title      string  `json:"title"`
				Duration   float64 `json:"duration"`
				DRM        bool    `json:"drm"`
				CurrentSrc string  `json:"currentSrc"`
			} `json:"value"`
		} `json:"result"`
	}
	if err := cdp.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression":    probeExpr,
		"returnByValue": true,
	}, &evalRes); err != nil {
		return
	}

	val := evalRes.Result.Value
	var fallbackCand *StreamCandidate
	if val.CurrentSrc != "" && !strings.HasPrefix(val.CurrentSrc, "blob:") {
		cookies := m.fetchTabCookies(ctx, cdp, sid)
		c, cerr := sn.InspectCandidate(ctx, val.CurrentSrc, "", pageURL, cdp.Version().UserAgent, cookies, m.tr)
		if errors.Is(cerr, ErrDRMProtected) {
			val.DRM = true
		} else if c != nil {
			fallbackCand = c
		}
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if strings.TrimSpace(val.Title) != "" {
		entry.title = strings.TrimSpace(val.Title)
	}
	if val.Duration > 0 {
		entry.durationSec = val.Duration
	}
	if val.DRM {
		entry.extraction.State = "drm"
		entry.extraction.Error = ErrDRMProtected.Error()
		entry.updatedAt = m.now()
		entry.notifyLocked()
		return
	}
	if fallbackCand != nil {
		m.recordCandidateLocked(entry, *fallbackCand)
	}
}

func headerValueCI(hdrs map[string]string, name string) string {
	for k, v := range hdrs {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Get возвращает текущее состояние открытой вкладки (GET /api/v1/browser/{id}).
func (m *Manager) Get(tabID string) (TabSnapshot, error) {
	m.mu.Lock()
	entry, ok := m.tabs[strings.TrimSpace(tabID)]
	exts := m.extReport.Loaded
	warns := m.extReport.Warnings
	if ok {
		m.lastActive = m.now()
	}
	m.mu.Unlock()
	if !ok {
		return TabSnapshot{}, ErrNotFound
	}
	return entry.snapshot(exts, warns), nil
}

// List возвращает список всех живых вкладок, отсортированный по времени открытия.
func (m *Manager) List() []TabSnapshot {
	m.mu.Lock()
	entries := make([]*tabEntry, 0, len(m.tabs))
	for _, e := range m.tabs {
		entries = append(entries, e)
	}
	exts := m.extReport.Loaded
	warns := m.extReport.Warnings
	m.mu.Unlock()

	out := make([]TabSnapshot, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.snapshot(exts, warns))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// WaitStream ожидает извлечения потока во вкладке не дольше timeout (по умолчанию browser.sniffTimeoutSec = 20 с).
func (m *Manager) WaitStream(ctx context.Context, tabID string, timeout time.Duration) (TabSnapshot, StreamCandidate, error) {
	if timeout <= 0 {
		sec := m.cfgSnapshot().Browser.SniffTimeoutSec
		if sec <= 0 {
			sec = 20
		}
		timeout = time.Duration(sec) * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		m.mu.Lock()
		entry, ok := m.tabs[strings.TrimSpace(tabID)]
		exts := m.extReport.Loaded
		warns := m.extReport.Warnings
		m.mu.Unlock()
		if !ok {
			return TabSnapshot{}, StreamCandidate{}, ErrNotFound
		}

		entry.mu.Lock()
		state := entry.extraction.State
		var best *StreamCandidate
		if entry.extraction.Best != nil {
			cp := *entry.extraction.Best
			best = &cp
		}
		ch := entry.notifyCh
		entry.mu.Unlock()

		snap := entry.snapshot(exts, warns)
		if state == "drm" {
			return snap, StreamCandidate{}, ErrDRMProtected
		}
		if state == "ready" && best != nil {
			return snap, *best, nil
		}
		if state == "failed" {
			return snap, StreamCandidate{}, ErrSourceNotReady
		}

		select {
		case <-ch:
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return snap, StreamCandidate{}, fmt.Errorf("%w (таймаут %s)", ErrSourceNotReady, timeout.Round(time.Second))
			}
			return snap, StreamCandidate{}, waitCtx.Err()
		}
	}
}

// Close закрывает вкладку в браузере и освобождает слот пула (DELETE /api/v1/browser/{id}).
func (m *Manager) Close(ctx context.Context, tabID string) error {
	m.mu.Lock()
	entry, ok := m.tabs[strings.TrimSpace(tabID)]
	if ok {
		delete(m.tabs, strings.TrimSpace(tabID))
		m.lastActive = m.now()
	}
	cdp := m.cdp
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if entry.unsub != nil {
		entry.unsub()
	}
	if cdp != nil && entry.targetID != "" {
		_ = cdp.CloseTarget(ctx, entry.targetID)
	}
	return nil
}

// SendInput отправляет клик мыши, нажатие клавиши, ввод текста или прокрутку во вкладку.
func (m *Manager) SendInput(ctx context.Context, tabID string, req InputRequest) error {
	m.mu.Lock()
	entry, ok := m.tabs[strings.TrimSpace(tabID)]
	cdp := m.cdp
	if ok {
		m.lastActive = m.now()
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if cdp == nil {
		return ErrBrowserDown
	}

	entry.mu.Lock()
	sid := entry.sessionID
	entry.mu.Unlock()

	kind := strings.ToLower(strings.TrimSpace(req.Type))
	switch kind {
	case "mouse", "click":
		if strings.TrimSpace(req.Selector) != "" {
			expr := fmt.Sprintf(`(function(sel){var el=document.querySelector(sel);if(el){el.click();return true;}return false;})(%q)`, req.Selector)
			return cdp.Call(ctx, sid, "Runtime.evaluate", map[string]any{"expression": expr}, nil)
		}
		if err := cdp.Call(ctx, sid, "Input.dispatchMouseEvent", map[string]any{
			"type": "mousePressed", "x": req.X, "y": req.Y, "button": "left", "clickCount": 1,
		}, nil); err != nil {
			return err
		}
		return cdp.Call(ctx, sid, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseReleased", "x": req.X, "y": req.Y, "button": "left", "clickCount": 1,
		}, nil)
	case "key":
		if strings.TrimSpace(req.Key) == "" {
			return fmt.Errorf("%w: для type=key требуется поле key", ErrBadInput)
		}
		if err := cdp.Call(ctx, sid, "Input.dispatchKeyEvent", map[string]any{
			"type": "keyDown", "key": req.Key,
		}, nil); err != nil {
			return err
		}
		return cdp.Call(ctx, sid, "Input.dispatchKeyEvent", map[string]any{
			"type": "keyUp", "key": req.Key,
		}, nil)
	case "text":
		if req.Text == "" {
			return fmt.Errorf("%w: для type=text требуется непустое поле text", ErrBadInput)
		}
		return cdp.Call(ctx, sid, "Input.insertText", map[string]any{"text": req.Text}, nil)
	case "scroll":
		dy := req.DeltaY
		if dy == 0 {
			dy = 300
		}
		return cdp.Call(ctx, sid, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseWheel", "x": req.X, "y": req.Y, "deltaX": req.DeltaX, "deltaY": dy,
		}, nil)
	default:
		return fmt.Errorf("%w: неизвестный тип ввода %q (ожидается mouse, key, text или scroll)", ErrBadInput, req.Type)
	}
}

// SetWindowMode перемещает окно Chrome на экран пользователя для входа/капчи (show/visible)
// или уводит его обратно за пределы экранов (hide/hidden).
func (m *Manager) SetWindowMode(ctx context.Context, tabID string, req WindowRequest) error {
	m.mu.Lock()
	entry, ok := m.tabs[strings.TrimSpace(tabID)]
	cdp := m.cdp
	if ok {
		m.lastActive = m.now()
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if cdp == nil {
		return ErrBrowserDown
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	var targetMode string
	switch mode {
	case "show", "visible":
		targetMode = "visible"
	case "hide", "hidden", "offscreen":
		targetMode = "hidden"
	default:
		return fmt.Errorf("%w: ожидается mode=show или mode=hide", ErrBadInput)
	}

	cfg := m.cfgSnapshot()
	entry.mu.Lock()
	targetID := entry.targetID
	entry.mu.Unlock()

	winID := 1
	var winRes struct {
		WindowID int `json:"windowId"`
	}
	if err := cdp.Call(ctx, "", "Browser.getWindowForTarget", map[string]any{"targetId": targetID}, &winRes); err == nil && winRes.WindowID > 0 {
		winID = winRes.WindowID
	}

	bounds := map[string]any{"windowState": "normal"}
	if targetMode == "visible" {
		left, top := 80, 80
		w, h := 1280, 800
		if req.X != nil {
			left = *req.X
		}
		if req.Y != nil {
			top = *req.Y
		}
		if req.Width != nil && *req.Width > 200 {
			w = *req.Width
		}
		if req.Height != nil && *req.Height > 200 {
			h = *req.Height
		}
		bounds["left"] = left
		bounds["top"] = top
		bounds["width"] = w
		bounds["height"] = h
	} else {
		left := offscreenX(cfg.Browser.WindowX)
		if req.X != nil && (*req.X <= -1000 || *req.X >= 10000) {
			left = *req.X
		}
		bounds["left"] = left
		bounds["top"] = cfg.Browser.WindowY
		bounds["width"] = cfg.Browser.WindowW
		bounds["height"] = cfg.Browser.WindowH
	}

	if err := cdp.Call(ctx, "", "Browser.setWindowBounds", map[string]any{
		"windowId": winID,
		"bounds":   bounds,
	}, nil); err != nil {
		return err
	}

	entry.mu.Lock()
	entry.windowMode = targetMode
	entry.updatedAt = m.now()
	entry.mu.Unlock()
	return nil
}

// ReloadExtensions перечитывает каталог config/extensions/ с сохранением профиля браузера.
func (m *Manager) ReloadExtensions(ctx context.Context, tabID string) (ReloadReport, error) {
	cfg := m.cfgSnapshot()
	if strings.TrimSpace(tabID) != "" {
		m.mu.Lock()
		_, ok := m.tabs[strings.TrimSpace(tabID)]
		m.mu.Unlock()
		if !ok {
			return ReloadReport{}, ErrNotFound
		}
	}

	cdp, _, err := m.ensureBrowser(ctx, cfg)
	if err != nil {
		// Даже если Chrome не установлен, отдаём честный отчёт сканирования папки только при живом CDP;
		// по контракту P-14 отсутствие браузера даёт 503 UPSTREAM_DOWN.
		return ReloadReport{}, err
	}
	report := LoadExtensionsViaCDP(ctx, cdp, cfg.Resolve(cfg.Browser.ExtensionsDir), m.lg)
	m.mu.Lock()
	m.extReport = report
	m.lastActive = m.now()
	m.mu.Unlock()
	return report, nil
}

// Suspend закрывает активные вкладки, CDP-клиент и дочерний процесс браузера
// без уничтожения фонового цикла менеджера (используется при срабатывании kill-switch).
func (m *Manager) Suspend() {
	m.mu.Lock()
	m.stopped = true
	cdp := m.cdp
	proc := m.proc
	m.cdp = nil
	m.proc = nil
	for id, t := range m.tabs {
		if t.unsub != nil {
			t.unsub()
		}
		delete(m.tabs, id)
	}
	m.mu.Unlock()

	if cdp != nil {
		_ = cdp.Close()
	}
	if proc != nil {
		_ = proc.Stop(3 * time.Second)
	}
}

// StopAll закрывает все открытые вкладки, CDP-клиент и дочерний процесс браузера
// (вызывается при остановке orc).
func (m *Manager) StopAll() {
	m.stopOnce.Do(func() { close(m.stopCh) })
	m.Suspend()
}

// ResetAfterKillSwitch возвращает менеджер в рабочее состояние после сброса kill-switch.
func (m *Manager) ResetAfterKillSwitch() {
	m.mu.Lock()
	m.stopped = false
	m.lastActive = m.now()
	m.mu.Unlock()
}

// Health возвращает текущее состояние фонового браузера и причины деградации для /api/v1/health (P-30).
func (m *Manager) Health() HealthSnapshot {
	if m == nil {
		return HealthSnapshot{State: "unknown", Reason: "менеджер браузера не инициализирован"}
	}
	cfg := m.cfgSnapshot()

	m.mu.Lock()
	stopped := m.stopped
	tabsCount := len(m.tabs)
	proc := m.proc
	cdp := m.cdp
	failedExts := len(m.extReport.Failed)
	restarts := m.restarts
	lastRestart := m.lastRestartAt
	crashErr := m.lastCrashErr
	m.mu.Unlock()

	snap := HealthSnapshot{
		State:         "ok",
		Tabs:          tabsCount,
		Restarts:      restarts,
		LastRestartAt: lastRestart,
	}
	if stopped {
		snap.State = "degraded"
		snap.Reason = "фоновый браузер остановлен внутренним kill-switch"
		return snap
	}
	if proc != nil {
		if !proc.Running() {
			snap.State = "degraded"
			if crashErr != "" {
				snap.Reason = "процесс Chrome завершился: " + crashErr
			} else if err := proc.ExitErr(); err != nil {
				snap.Reason = "процесс Chrome завершился: " + err.Error()
			} else {
				snap.Reason = "процесс Chrome не запущен при активном дескрипторе"
			}
			return snap
		}
		snap.Running = true
	} else if cdp != nil {
		snap.Running = true
	}
	if crashErr != "" && !snap.Running {
		snap.State = "degraded"
		snap.Reason = crashErr
		return snap
	}
	if failedExts > 0 {
		snap.State = "degraded"
		snap.Reason = fmt.Sprintf("не загружено расширений MV3: %d", failedExts)
		return snap
	}
	if !snap.Running && m.findBin != nil {
		if _, err := m.findBin(cfg.Browser.Binary); err != nil {
			snap.State = "degraded"
			snap.Reason = "исполняемый файл Chrome/Edge не найден — онлайн-источники недоступны"
			return snap
		}
	}
	return snap
}

// WatchdogCheck проверяет живость браузера при наличии открытых вкладок (для jobs.Watchdog).
func (m *Manager) WatchdogCheck(_ context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || len(m.tabs) == 0 {
		return nil
	}
	if m.proc != nil && !m.proc.Running() {
		if err := m.proc.ExitErr(); err != nil {
			return fmt.Errorf("фоновый Chrome упал: %w", err)
		}
		return fmt.Errorf("фоновый Chrome завершился при %d активных вкладках", len(m.tabs))
	}
	return nil
}

// WatchdogRestart перезапускает фоновый Chrome после аварийного завершения.
func (m *Manager) WatchdogRestart(ctx context.Context) error {
	if m == nil {
		return nil
	}
	cfg := m.cfgSnapshot()
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return nil
	}
	oldCDP := m.cdp
	m.cdp = nil
	m.proc = nil
	m.mu.Unlock()
	if oldCDP != nil {
		_ = oldCDP.Close()
	}

	_, _, err := m.ensureBrowser(ctx, cfg)
	m.mu.Lock()
	if err != nil {
		m.lastCrashErr = err.Error()
	} else {
		m.restarts++
		m.lastRestartAt = m.now()
		m.lastCrashErr = ""
	}
	m.mu.Unlock()
	return err
}
