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
	// keyGap — минимальная пауза между ключами: ТВ не любит очередь нажатий.
	keyGap = 120 * time.Millisecond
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
		// Как в config.xml и дефолте конфига (Jellyfin01.App): старое имя
		// OrcTv00.App уводило команды в несуществующее приложение (rev/3.md №11).
		c.cfg.AppID = "Jellyfin01.App"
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
		return keyGap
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
	if !c.Configured() {
		return ErrNotConfigured
	}
	if times <= 0 {
		times = 1
	}
	if times > 20 {
		times = 20 // защита от зацикленной панели
	}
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
		} else if err := c.keyCmd(ctx, "Click", key); err != nil {
			return err
		}
		// Пауза KeyDelay между ЛЮБЫМИ нажатиями — и между удержаниями тоже:
		// раньше ветка hold делала continue без паузы, и ТВ терял команды при
		// быстрой серии (rev/consensus.md F29).
		if i+1 < times {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.KeyDelay()):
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

// appPath — путь REST для запуска приложения: appId экранируется как сегмент
// пути (в имени бывают пробелы и спецсимволы) — rev/3.md №11, rev/consensus.md F29.
func appPath(appID string) string {
	return "applications/" + url.PathEscape(appID)
}

// LaunchApp запускает приложение ТВ по appId (REST проще и надёжнее WS-события).
func (c *Client) LaunchApp(ctx context.Context, appID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if strings.TrimSpace(appID) == "" {
		return fmt.Errorf("%w: не указан appId приложения ТВ", ErrBadInput)
	}
	reqCtx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		c.baseURL()+appPath(appID), nil)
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
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("%w: %q не похож на адрес страницы", ErrBadInput, rawURL)
	}
	u = parsed.String()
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

// broadcastAddr — широковещательный адрес подсети для WOL. net.IP из
// net.Interfaces() бывает 16-байтовым (IPv4-mapped), а маска — 4-байтовой:
// прежний broadcast[3] |= 0xff «для /24» бил не в тот байт и годился только
// для /24. Теперь — через To4() и настоящую маску, для любой длины префикса
// (rev/3.md №11, rev/consensus.md F29).
func broadcastAddr(ipnet *net.IPNet) net.IP {
	ip4 := ipnet.IP.To4()
	if ip4 == nil {
		return nil
	}
	mask4 := ipnet.Mask
	if len(mask4) == 16 {
		mask4 = mask4[12:]
	}
	if len(mask4) != 4 {
		return nil
	}
	out := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		out[i] = ip4[i] | ^mask4[i]
	}
	return out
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
			broadcast := broadcastAddr(ipnet)
			if broadcast == nil {
				continue
			}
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
