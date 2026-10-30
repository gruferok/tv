// Package tvctl — телевизор как управляемое устройство: Samsung Remote Control API,
// Wake-on-LAN и хранение токена паринга (docs/12 §5.6).
//
// Что умеет (всё — вне нашего приложения на ТВ, «уровень ТВ»):
//   - ключи пульта: ws://ТВ:8001 (2016+) или wss://ТВ:8002 с токеном (2018+);
//   - запуск приложения ТВ по appId (в т. ч. нашего OrcTv00.App) — REST /api/v2/applications/{id};
//   - открытие URL в браузере ТВ (org.tizen.browser) — WS ms.channel.emit ed.apps.launch;
//   - device-info ТВ — REST /api/v2/;
//   - включение по MAC (Wake-on-LAN).
//
// Протокол сверен по исходникам samsungtvws (источник [12] в docs/12 §12) и
// проверяется на нашем ТВ тестом T-25: порт по умолчанию, токен паринга и
// поведение ms.browser для 2017 M-серии.
package tvctl

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	"orc/internal/wsx"
)

// Таймауты: ТВ в LAN отвечает быстро, но после сна — до нескольких секунд.
const (
	dialTimeout = 5 * time.Second
	ioTimeout   = 10 * time.Second
	// KeyGap — минимальная пауза между ключами: ТВ не любит очередь нажатий.
	KeyGap = 120 * time.Millisecond
)

// Ограничения входа пульта: панель — LAN-инструмент за токеном, но принимать
// «нажми 100 000 раз» или `javascript:`-адрес от неё незачем (C19).
const (
	// MaxKeyTimes — предел нажатий за один запрос: 20 кликов по 120 мс — это
	// 2,4 с, а 20 удержаний по 700 мс уже упираются в 15-секундный контекст.
	MaxKeyTimes = 20
	// maxBrowserURLLen — предел длины адреса для браузера ТВ.
	maxBrowserURLLen = 2048
)

// ErrNotConfigured — ТВ не описан в конфиге (tv.ip пуст): команды уровня ТВ недоступны.
var ErrNotConfigured = errors.New("tvctl: адрес ТВ не задан (tv.ip в config/orc.config.json)")

// ErrBadInput — ошибка в запросе, а не в ТВ: API отвечает 400, а не 503
// UPSTREAM_DOWN (иначе панель пишет «ТВ не ответил», хотя ТВ тут не при чём).
var ErrBadInput = errors.New("tvctl: неверный запрос")

// ErrTVUnreachable — ТВ не ответил (выключен, другой IP, Remote Control отключён).
var ErrTVUnreachable = errors.New("tvctl: ТВ недоступен")

// Key — ключ пульта ТВ (WS-remote). Имена — как в API Samsung: KEY_*.
type Key = string

// Клиент Samsung Remote Control.
type Client struct {
	cfg config.TV
	lg  *log.Logger
	// onToken — куда сообщить о новом токене паринга, чтобы main сохранил его
	// в конфиг: иначе после перезапуска orc ТВ снова спросит «Разрешить».
	onToken func(string)

	mu       sync.Mutex
	conn     *wsx.Conn // текущее соединение; переустанавливается при обрыве
	token    string    // токен паринга (8002); приходит в ответе на первое подключение
	lastPing time.Time
}

// New создаёт клиент. Токен паринга берётся из конфига, а при первом подключении
// к 8002 ТВ показывает на экране «Разрешить» и присылает токен — он запоминается
// в памяти процесса и попадает в конфиг через PUT /api/v1/config.
// New создаёт клиента ТВ. onToken (может быть nil) вызывается, когда ТВ прислал
// токен паринга — main сохраняет его в конфиг (docs/12 §5.6).
func New(cfg config.TV, lg *log.Logger, onToken func(string)) *Client {
	c := &Client{cfg: cfg, lg: lg, token: strings.TrimSpace(cfg.Token), onToken: onToken}
	if c.cfg.Port == 0 {
		c.cfg.Port = 8001
	}
	if c.cfg.AppID == "" {
		c.cfg.AppID = "OrcTv00.App"
	}
	if c.cfg.BrowserAppID == "" {
		c.cfg.BrowserAppID = "org.tizen.browser"
	}
	return c
}

// Configured — заполнен ли адрес ТВ (без него команды уровня ТВ не имеют смысла).
func (c *Client) Configured() bool {
	return c != nil && strings.TrimSpace(c.cfg.IP) != ""
}

// Token — текущий токен паринга (пусто, если ТВ на 8001 или паринг не пройден).
func (c *Client) Token() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// SetToken сохраняет токен паринга (после «Разрешить» на ТВ).
func (c *Client) SetToken(token string) {
	if c == nil {
		return
	}
	token = strings.TrimSpace(token)
	c.mu.Lock()
	changed := c.token != token
	c.token = token
	onToken := c.onToken
	c.mu.Unlock()
	// Сообщаем только при смене: ТВ может повторять токен в каждом ответе,
	// а перезапись конфига на каждое сообщение — лишняя работа на диске.
	if changed && onToken != nil {
		onToken(token)
	}
}

// KeyDelay — пауза между ключами из конфига (ТВ теряет нажатия при нулевой задержке).
func (c *Client) KeyDelay() time.Duration {
	if c == nil || c.cfg.KeyDelayMs <= 0 {
		return KeyGap
	}
	return time.Duration(c.cfg.KeyDelayMs) * time.Millisecond
}

// baseURL — REST-адрес ТВ: http://IP:8001/api/v2/ (или https на 8002).
func (c *Client) baseURL() string {
	scheme := "http"
	if c.cfg.Port == 8002 {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(c.cfg.IP, itoa(c.cfg.Port)) + "/api/v2/"
}

// wsURL — адрес канала удалённого управления.
//
// name — base64 от имени клиента (так требует Samsung), token уходит только на 8002.
func (c *Client) wsURL() string {
	scheme := "ws"
	if c.cfg.Port == 8002 {
		scheme = "wss"
	}
	name := base64.StdEncoding.EncodeToString([]byte("orc"))
	u := scheme + "://" + net.JoinHostPort(c.cfg.IP, itoa(c.cfg.Port)) +
		"/api/v2/channels/samsung.remote.control?name=" + name
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	if c.cfg.Port == 8002 && token != "" {
		u += "&token=" + token
	}
	return u
}

// ensureConn держит одно живое соединение с ТВ (ТВ роняет его после простоя).
func (c *Client) ensureConn(ctx context.Context) (*wsx.Conn, error) {
	c.mu.Lock()
	if c.conn != nil {
		select {
		case <-c.conn.Done():
			c.conn = nil
		default:
			conn := c.conn
			c.mu.Unlock()
			return conn, nil
		}
	}
	c.mu.Unlock()

	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := wsx.Dial(dialCtx, c.wsURL(), wsx.Options{InsecureSkipVerify: true})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTVUnreachable, err)
	}
	c.startReader(conn)
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = conn
	c.mu.Unlock()
	if c.lg != nil {
		c.lg.Info("ТВ: соединение с WS-remote установлено", "tv", c.cfg.IP, "port", c.cfg.Port)
	}
	return conn, nil
}

// startReader — фоновое чтение канала. Нужно для токена паринга: на 8002 ТВ
// присылает его ответом на первое же сообщение, но только после того, как
// пользователь нажмёт «Разрешить» на экране ТВ, — это может быть через минуту.
// Ждать ответ в потоке команды нельзя (команда должна уйти сразу), поэтому читаем
// отдельной горутиной, как это делает samsungtvws.
func (c *Client) startReader(conn *wsx.Conn) {
	go func() {
		defer func() { _ = conn.Close() }()
		for {
			var msg map[string]any
			if err := conn.ReadJSON(&msg); err != nil {
				return // соединение закрыли или оборвалось — читатель больше не нужен
			}
			c.captureToken(msg)
		}
	}()
}

// send пишет сообщение в канал. Ответ не ждём: протокол ТВ отвечает не на всё,
// а токен паринга забирает фоновый читатель (startReader).
func (c *Client) send(ctx context.Context, msg map[string]any) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	conn, err := c.ensureConn(ctx)
	if err != nil {
		return err
	}
	if err := conn.WriteJSON(msg); err != nil {
		c.dropConn(conn)
		return fmt.Errorf("%w: %v", ErrTVUnreachable, err)
	}
	return nil
}

// dropConn закрывает соединение, чтобы следующая команда переустановила его.
func (c *Client) dropConn(conn *wsx.Conn) {
	c.mu.Lock()
	if c.conn == conn {
		c.conn = nil
	}
	c.mu.Unlock()
	_ = conn.Close()
}

// captureToken — при первом подключении к 8002 ТВ присылает токен паринга.
func (c *Client) captureToken(reply map[string]any) {
	data, ok := reply["data"].(map[string]any)
	if !ok {
		return
	}
	token, _ := data["token"].(string)
	if token == "" {
		return
	}
	c.SetToken(token) // SetToken сам донесёт токен наверх — он уйдёт в конфиг
	if c.lg != nil {
		c.lg.Info("ТВ: устройство разрешило управление (токен паринга получен)", "tv", c.cfg.IP)
	}
}

// Key отправляет ключ пульта times раз (удержание = Press → пауза → Release).
func (c *Client) Key(ctx context.Context, key Key, times int, hold time.Duration) error {
	return c.KeyCtx(ctx, key, times, hold)
}

// ClampKeyTimes приводит число нажатий к допустимому: 0 и отрицательные — одно
// нажатие, больше MaxKeyTimes — MaxKeyTimes. Вынесено отдельно, чтобы API могло
// сказать клиенту «столько не жми», а не молча урезать (C19).
func ClampKeyTimes(times int) int {
	if times <= 0 {
		return 1
	}
	if times > MaxKeyTimes {
		return MaxKeyTimes
	}
	return times
}

// KeyCtx — Key с общим клэмпом; удержание тоже уважает KeyGap между повторами.
func (c *Client) KeyCtx(ctx context.Context, key Key, times int, hold time.Duration) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	times = ClampKeyTimes(times)
	for i := 0; i < times; i++ {
		if hold > 0 {
			if err := c.keyCmd(ctx, "Press", key); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(hold):
			}
			if err := c.keyCmd(ctx, "Release", key); err != nil {
				return err
			}
			/* Пауза и между удержаниями: без неё 20 «длинных нажатий» идут
			   вплотную, и ТВ теряет часть (та же причина, что и KeyGap). */
			if i+1 < times {
				if err := sleepCtx(ctx, c.KeyDelay()); err != nil {
					return err
				}
			}
			continue
		}
		if err := c.keyCmd(ctx, "Click", key); err != nil {
			return err
		}
		if i+1 < times {
			if err := sleepCtx(ctx, c.KeyDelay()); err != nil {
				return err
			}
		}
	}
	return nil
}

// keyCmd — одно сообщение ms.remote.control.
func (c *Client) keyCmd(ctx context.Context, cmd, key Key) error {
	err := c.send(ctx, map[string]any{
		"method": "ms.remote.control",
		"params": map[string]any{
			"Cmd":          cmd,
			"DataOfCmd":    key,
			"Option":       "false",
			"TypeOfRemote": "SendRemoteKey",
		},
	})
	return err
}

// LaunchApp запускает приложение ТВ по appId (REST проще и надёжнее WS-события).
func (c *Client) LaunchApp(ctx context.Context, appID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	appID, err := NormalizeAppID(appID)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		c.baseURL()+"applications/"+url.PathEscape(appID), nil)
	if err != nil {
		return err
	}
	resp, err := tvHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTVUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%w: ТВ ответил %s на запуск %s", ErrTVUnreachable, resp.Status, appID)
	}
	if c.lg != nil {
		c.lg.Info("ТВ: приложение запущено", "tv", c.cfg.IP, "appId", appID)
	}
	return nil
}

// OpenURL открывает адрес в браузере ТВ (org.tizen.browser, NATIVE_LAUNCH + metaTag).
func (c *Client) OpenURL(ctx context.Context, rawURL string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	u, err := NormalizeBrowserURL(rawURL)
	if err != nil {
		return err
	}
	err = c.send(ctx, map[string]any{
		"method": "ms.channel.emit",
		"params": map[string]any{
			"event": "ed.apps.launch",
			"to":    "host",
			"data": map[string]any{
				"action_type": "NATIVE_LAUNCH",
				"appId":       c.cfg.BrowserAppID,
				"metaTag":     u,
			},
		},
	})
	if err != nil {
		return err
	}
	if c.lg != nil {
		c.lg.Info("ТВ: адрес отправлен в браузер ТВ", "tv", c.cfg.IP, "url", u)
	}
	return nil
}

// NormalizeBrowserURL проверяет и нормализует адрес для браузера ТВ.
//
// Разрешены только http и https: `file:`, `javascript:`, `data:` и прочие схемы
// браузер ТВ исполнил бы в своём контексте, а панель — не тот источник, которому
// это можно доверять (C19). Адрес без схемы считается http (как в панели).
func NormalizeBrowserURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", fmt.Errorf("%w: пустой адрес страницы", ErrBadInput)
	}
	if len(u) > maxBrowserURLLen {
		return "", fmt.Errorf("%w: адрес длиннее %d символов", ErrBadInput, maxBrowserURLLen)
	}
	for _, r := range u {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: в адресе управляющий символ", ErrBadInput)
		}
	}
	if !hasExplicitScheme(u) {
		/* Адрес без схемы (в т. ч. host:port/путь) считаем http — как панель. */
		u = "http://" + u
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return "", fmt.Errorf("%w: %q не похож на адрес страницы", ErrBadInput, raw)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: схема %q не разрешена (только http/https)", ErrBadInput, parsed.Scheme)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("%w: в адресе нет хоста", ErrBadInput)
	}
	parsed.Scheme = scheme
	return parsed.String(), nil
}

// hasExplicitScheme отличает «javascript:alert(1)» (схема есть) от
// «example.com:8000/page» (это host:port без схемы). url.Parse сам такую
// разницу не видит: «example.com» для него — схема.
func hasExplicitScheme(u string) bool {
	if i := strings.Index(u, "://"); i > 0 {
		return true
	}
	j := strings.Index(u, ":")
	if j <= 0 {
		return false
	}
	rest := u[j+1:]
	k := 0
	for k < len(rest) && rest[k] >= '0' && rest[k] <= '9' {
		k++
	}
	// «example.com:8000», «example.com:8000/путь» — порт, а не схема.
	if k > 0 && (k == len(rest) || rest[k] == '/' || rest[k] == '?' || rest[k] == '#') {
		return false
	}
	return true
}

// NormalizeAppID проверяет appId приложения ТВ. Пустой, с «..» или с
// разделителями пути — это уже не appId, а попытка увести REST-запрос на
// другой маршрут ТВ (C19).
func NormalizeAppID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", fmt.Errorf("%w: не указан appId приложения ТВ", ErrBadInput)
	}
	if len(id) > 128 {
		return "", fmt.Errorf("%w: appId длиннее 128 символов", ErrBadInput)
	}
	if strings.Contains(id, "..") {
		return "", fmt.Errorf("%w: appId не должен содержать «..»", ErrBadInput)
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '?' || r == '#' || r == '%' {
			return "", fmt.Errorf("%w: недопустимый символ %q в appId", ErrBadInput, r)
		}
	}
	return id, nil
}

// sleepCtx — пауза с уважением к отмене контекста.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Info — device-info ТВ (модель, прошивка, разрешение) для диагностики.
func (c *Client) Info(ctx context.Context) (map[string]any, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	reqCtx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := tvHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTVUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: ТВ ответил %s на запрос device-info", ErrTVUnreachable, resp.Status)
	}
	var device map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&device); err != nil {
		return nil, fmt.Errorf("tvctl: ответ device-info не разобран: %w", err)
	}
	return map[string]any{"device": device, "ip": c.cfg.IP, "port": c.cfg.Port}, nil
}

// Wake посылает Wake-on-LAN magic packet на MAC ТВ.
func (c *Client) Wake(ctx context.Context) error {
	mac := strings.TrimSpace(c.cfg.MAC)
	if mac == "" {
		return fmt.Errorf("%w: MAC ТВ не задан (tv.mac) — будить нечем", ErrBadInput)
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return fmt.Errorf("%w: tv.mac %q не является MAC-адресом", ErrBadInput, mac)
	}
	packet := make([]byte, 0, 102)
	packet = append(packet, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff)
	for i := 0; i < 16; i++ {
		packet = append(packet, hw...)
	}
	// Широковещательно в свою подсеть: WOL идёт до того, как ТВ получит IP.
	ifaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("tvctl: не удалось перечислить интерфейсы: %w", err)
	}
	var sent int
	for _, iface := range ifaces {
		if iface.Flags&net.FlagBroadcast == 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLoopback() {
				continue
			}
			broadcast := ipnet.IP.Mask(ipnet.Mask)
			broadcast[3] |= 0xff // /24 — наш случай (docs/09 §2); для иных масок уточняется при необходимости
			dialer := net.Dialer{}
			conn, err := dialer.DialContext(ctx, "udp4", net.JoinHostPort(broadcast.String(), "9"))
			if err != nil {
				continue
			}
			if _, err := conn.Write(packet); err == nil {
				sent++
			}
			_ = conn.Close()
		}
	}
	if sent == 0 {
		return fmt.Errorf("tvctl: не удалось отправить WOL (нет подходящего интерфейса)")
	}
	if c.lg != nil {
		c.lg.Info("ТВ: отправлен Wake-on-LAN", "tv", c.cfg.IP, "mac", mac)
	}
	return nil
}

// Close закрывает соединение с ТВ (при остановке orc).
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// tvHTTPClient — HTTP-клиент для ТВ.
//
// TLS-сертификат ТВ самоподписанный, а корневого сертификата Samsung у ПК нет:
// проверку цепочки отключаем. Это осознанно: разговор идёт только внутри LAN
// (ADR-16), наружу порты ТВ не публикуются, а альтернативы — тащить свой CA на ТВ —
// нет (docs/12 §3.2).
func tvHTTPClient() *http.Client {
	return &http.Client{
		Timeout: ioTimeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, // #nosec G402
		},
	}
}

// itoa — маленький помощник, чтобы не тянуть strconv ради порта.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [8]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
