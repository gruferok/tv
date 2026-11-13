package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/wsx"
)

// CommandTimeout — жёсткий таймаут одной команды CDP (docs/14 P-11: 10 с).
const CommandTimeout = 10 * time.Second

// maxManifestBytes — предел скачиваемого текста плейлиста (.m3u8/.mpd) для сниффера.
const maxManifestBytes = 2 << 20

// Conn — абстракция WebSocket-соединения CDP (реализуется *wsx.Conn и тестовым дублёром).
type Conn interface {
	WriteJSON(v any) error
	ReadJSON(v any) error
	Close() error
}

// VersionInfo — паспорт отладчика из GET http://127.0.0.1:<port>/json/version.
type VersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// Transport инкапсулирует весь сетевой ввод-вывод CDP и загрузку манифестов,
// чтобы юнит-тесты пакета работали на in-memory фейках без сокетов.
type Transport struct {
	FetchVersion func(ctx context.Context, port int) (VersionInfo, error)
	DialWS       func(ctx context.Context, wsURL string) (Conn, error)
	FetchText    func(ctx context.Context, rawURL string, headers map[string]string) ([]byte, string, error)
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "127.0.0.1" || h == "localhost" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// DefaultTransport создаёт боевой транспорт поверх net/http и internal/wsx.
// Все соединения CDP жёстко ограничены 127.0.0.1 (ADR-16).
func DefaultTransport() Transport {
	httpCli := &http.Client{Timeout: 5 * time.Second}
	return Transport{
		FetchVersion: func(ctx context.Context, port int) (VersionInfo, error) {
			if port < 1024 || port > 65535 {
				return VersionInfo{}, fmt.Errorf("%w: порт CDP вне диапазона", ErrBadInput)
			}
			endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
			if err != nil {
				return VersionInfo{}, err
			}
			resp, err := httpCli.Do(req)
			if err != nil {
				return VersionInfo{}, fmt.Errorf("%w: %v", ErrBrowserDown, err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return VersionInfo{}, fmt.Errorf("%w: /json/version ответил HTTP %d", ErrBrowserDown, resp.StatusCode)
			}
			var info VersionInfo
			if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
				return VersionInfo{}, fmt.Errorf("%w: разбор /json/version: %v", ErrBrowserDown, err)
			}
			u, err := url.Parse(info.WebSocketDebuggerURL)
			if err != nil || !isLoopbackHost(u.Hostname()) {
				return VersionInfo{}, fmt.Errorf("%w: webSocketDebuggerUrl обязан указывать на 127.0.0.1", ErrBrowserDown)
			}
			return info, nil
		},
		DialWS: func(ctx context.Context, wsURL string) (Conn, error) {
			u, err := url.Parse(wsURL)
			if err != nil || !isLoopbackHost(u.Hostname()) {
				return nil, fmt.Errorf("%w: соединение CDP разрешено только на 127.0.0.1", ErrBrowserDown)
			}
			dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			conn, err := wsx.Dial(dialCtx, wsURL, wsx.Options{})
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrBrowserDown, err)
			}
			return conn, nil
		},
		FetchText: func(ctx context.Context, rawURL string, headers map[string]string) ([]byte, string, error) {
			reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
			if err != nil {
				return nil, "", err
			}
			for k, v := range headers {
				if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
					req.Header.Set(k, v)
				}
			}
			resp, err := httpCli.Do(req)
			if err != nil {
				return nil, "", err
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return nil, "", fmt.Errorf("HTTP %d при чтении манифеста", resp.StatusCode)
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
			if err != nil {
				return nil, "", err
			}
			return body, resp.Header.Get("Content-Type"), nil
		},
	}
}

// CDPEvent — входящее событие DevTools Protocol.
type CDPEvent struct {
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
}

type cdpRequest struct {
	ID        int64  `json:"id"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string {
	return fmt.Sprintf("cdp (%d): %s", e.Code, e.Message)
}

type cdpIncoming struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

type eventSub struct {
	id        int64
	sessionID string // пусто — подписка на все сессии и глобальные события
	ch        chan CDPEvent
	stop      chan struct{}
	once      sync.Once
}

func (s *eventSub) close() {
	s.once.Do(func() { close(s.stop) })
}

// CDPClient — мультиплексирующий клиент Chrome DevTools Protocol поверх Conn.
type CDPClient struct {
	conn    Conn
	version VersionInfo

	nextID  atomic.Int64
	subSeq  atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan cdpReply
	subs    map[int64]*eventSub
	closed  chan struct{}
	closeMu sync.Once
}

// ConnectCDP запрашивает /json/version и открывает WebSocket-сессию CDP.
func ConnectCDP(ctx context.Context, port int, tr Transport) (*CDPClient, error) {
	if tr.FetchVersion == nil || tr.DialWS == nil {
		return nil, errors.New("browser: транспорт CDP не инициализирован")
	}
	ver, err := tr.FetchVersion(ctx, port)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(ver.WebSocketDebuggerURL)
	if err != nil || !isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("%w: некорректный адрес отладчика %q", ErrBrowserDown, ver.WebSocketDebuggerURL)
	}
	conn, err := tr.DialWS(ctx, ver.WebSocketDebuggerURL)
	if err != nil {
		return nil, err
	}
	return NewCDPClient(conn, ver), nil
}

// NewCDPClient оборачивает открытое WebSocket-соединение в мультиплексор CDP.
func NewCDPClient(conn Conn, ver VersionInfo) *CDPClient {
	c := &CDPClient{
		conn:    conn,
		version: ver,
		pending: map[int64]chan cdpReply{},
		subs:    map[int64]*eventSub{},
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Version возвращает паспорт подключённого браузера.
func (c *CDPClient) Version() VersionInfo { return c.version }

// Done закрывается при обрыве или закрытии соединения CDP.
func (c *CDPClient) Done() <-chan struct{} { return c.closed }

// Close закрывает WebSocket-сессию и освобождает подписчиков.
func (c *CDPClient) Close() error {
	var err error
	c.closeMu.Do(func() {
		err = c.conn.Close()
		close(c.closed)
		c.mu.Lock()
		for id, ch := range c.pending {
			ch <- cdpReply{err: ErrBrowserDown}
			delete(c.pending, id)
		}
		for id, sub := range c.subs {
			sub.close()
			delete(c.subs, id)
		}
		c.mu.Unlock()
	})
	return err
}

func (c *CDPClient) readLoop() {
	defer func() { _ = c.Close() }()
	for {
		var msg cdpIncoming
		if err := c.conn.ReadJSON(&msg); err != nil {
			return
		}
		if msg.ID != 0 {
			c.mu.Lock()
			ch, ok := c.pending[msg.ID]
			if ok {
				delete(c.pending, msg.ID)
			}
			c.mu.Unlock()
			if ok {
				var callErr error
				if msg.Error != nil {
					callErr = msg.Error
				}
				ch <- cdpReply{result: msg.Result, err: callErr}
			}
			continue
		}
		if msg.Method != "" {
			ev := CDPEvent{Method: msg.Method, SessionID: msg.SessionID, Params: msg.Params}
			c.mu.Lock()
			subs := make([]*eventSub, 0, len(c.subs))
			for _, sub := range c.subs {
				if sub.sessionID == "" || sub.sessionID == ev.SessionID {
					subs = append(subs, sub)
				}
			}
			c.mu.Unlock()
			for _, sub := range subs {
				select {
				case sub.ch <- ev:
				case <-sub.stop:
				default:
					// Буфер переполнен — не блокируем читающий цикл CDP.
				}
			}
		}
	}
}

// Subscribe подписывает обработчик на события конкретной sessionID (или всех при пустой строке).
// Обработчик вызывается в отдельной горутине, поэтому внутри него безопасно вызывать Call().
func (c *CDPClient) Subscribe(sessionID string, fn func(CDPEvent)) func() {
	id := c.subSeq.Add(1)
	sub := &eventSub{
		id:        id,
		sessionID: sessionID,
		ch:        make(chan CDPEvent, 64),
		stop:      make(chan struct{}),
	}
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return func() {}
	default:
		c.subs[id] = sub
	}
	c.mu.Unlock()

	go func() {
		for {
			select {
			case <-sub.stop:
				return
			case <-c.closed:
				return
			case ev := <-sub.ch:
				fn(ev)
			}
		}
	}()

	return func() {
		c.mu.Lock()
		delete(c.subs, id)
		c.mu.Unlock()
		sub.close()
	}
}

// Call отправляет команду CDP с уникальным id и ждёт ответа не дольше CommandTimeout (10 с).
func (c *CDPClient) Call(ctx context.Context, sessionID, method string, params any, out any) error {
	select {
	case <-c.closed:
		return ErrBrowserDown
	default:
	}
	callCtx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()

	id := c.nextID.Add(1)
	replyCh := make(chan cdpReply, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return ErrBrowserDown
	default:
		c.pending[id] = replyCh
	}
	c.mu.Unlock()

	req := cdpRequest{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	}
	if err := c.conn.WriteJSON(req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrBrowserDown, err)
	}

	select {
	case rep := <-replyCh:
		if rep.err != nil {
			return rep.err
		}
		if out != nil && len(rep.result) > 0 {
			if err := json.Unmarshal(rep.result, out); err != nil {
				return fmt.Errorf("cdp %s: разбор ответа: %w", method, err)
			}
		}
		return nil
	case <-callCtx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("cdp %s: превышен таймаут команды (%w)", method, callCtx.Err())
	case <-c.closed:
		return ErrBrowserDown
	}
}

// CreateAndAttach создаёт новую вкладку и присоединяется к ней с flatten:true.
func (c *CDPClient) CreateAndAttach(ctx context.Context, initialURL string) (string, string, error) {
	if initialURL == "" {
		initialURL = "about:blank"
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": initialURL}, &created); err != nil {
		return "", "", err
	}
	if created.TargetID == "" {
		return "", "", errors.New("cdp Target.createTarget вернул пустой targetId")
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attached); err != nil {
		_ = c.CloseTarget(ctx, created.TargetID)
		return "", "", err
	}
	if attached.SessionID == "" {
		_ = c.CloseTarget(ctx, created.TargetID)
		return "", "", errors.New("cdp Target.attachToTarget вернул пустой sessionId")
	}
	return created.TargetID, attached.SessionID, nil
}

// CloseTarget закрывает вкладку в браузере.
func (c *CDPClient) CloseTarget(ctx context.Context, targetID string) error {
	if strings.TrimSpace(targetID) == "" {
		return nil
	}
	return c.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": targetID}, nil)
}
