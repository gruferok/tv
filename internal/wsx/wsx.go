// Package wsx — минимальный WebSocket-клиент (RFC 6455) на стандартной библиотеке.
//
// Зачем свой: orc — один .exe без рантайма (ADR-4), а внешних зависимостей мы не добавляем
// (go.mod содержит только SQLite-драйвер). WebSocket нужен двум потребителям:
//   - Samsung Remote Control API (internal/tvctl): ws://ТВ:8001 / wss://ТВ:8002;
//   - Chrome DevTools Protocol (internal/browser, Спринт 9): 127.0.0.1:9222.
//
// Реализовано ровно то, что нужно этим протоколам: текстовые кадры с JSON,
// маскирование клиентских кадров, ответы на ping, закрытие по таймауту.
// Бинарные кадры и фрагментация произвольного размера не поддерживаются.
package wsx

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// wsGUID — RFC 6455 §1.3: константа для вычисления Sec-WebSocket-Accept.
var wsGUID = []byte("258EAFA5-E914-47DA-95CA-C5AB0DC85B11")

// maxFrame — предохранитель: кадр больше этого считаем ошибкой протокола
// (ответы ТВ и CDP измеряются килобайтами).
const maxFrame = 16 << 20

// writeTimeout — ограничение на одну запись кадра (снимается после записи,
// см. writeFrame: net.Conn понимает только абсолютные дедлайны).
const writeTimeout = 10 * time.Second

// ErrClosed — соединение закрыто (локально или другой стороной).
var ErrClosed = errors.New("wsx: соединение закрыто")

// Conn — клиентское WebSocket-соединение.
//
// Потокобезопасен только в части «один читатель / один писатель»: методы чтения
// и записи защищают свой буфер отдельными мьютексами, но вызывать ReadJSON
// одновременно из двух горутин нельзя.
type Conn struct {
	conn net.Conn
	br   *bufio.Reader

	wmu      sync.Mutex
	closeMu  sync.Once
	closed   chan struct{}
	closeErr error

	// client — сторона соединения: клиент (Dial) маскирует исходящие кадры,
	// сервер обязан слать их без маски (RFC 6455 §5.1). Без этого флага Conn
	// нельзя переиспользовать как серверный: строгий клиент рвёт соединение
	// на маскированном серверном кадре (rev/3.md №3, rev/consensus.md F23).
	client bool
}

// Options — настройки соединения.
type Options struct {
	// InsecureSkipVerify — не проверять TLS-сертификат сервера. Нужен Samsung TV
	// (wss://ТВ:8002): сертификат самоподписанный, корневого сертификата Samsung
	// на ПК нет (docs/12 §3.2). Включается точечно, только для ТВ в своей LAN
	// (ADR-16); для CDP на 127.0.0.1 проверка не мешает.
	InsecureSkipVerify bool
}

// Dial соединяется с ws:// или wss:// адресом и выполняет рукопожатие.
func Dial(ctx context.Context, rawURL string, opts Options) (*Conn, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("wsx: адрес %q не разбирается: %w", rawURL, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return nil, fmt.Errorf("wsx: схема %s не поддерживается (нужен ws:// или wss://)", u.Scheme)
	}
	host := u.Host
	if host == "" {
		return nil, fmt.Errorf("wsx: в адресе %q нет хоста", rawURL)
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		if scheme == "wss" {
			host = net.JoinHostPort(host, "443")
		} else {
			host = net.JoinHostPort(host, "80")
		}
	}
	hostname, _, _ := net.SplitHostPort(host)

	// KeepAlive задаём явно: без него соединение, потерявшее связь без RST
	// (выдернули кабель, ТВ ушёл в глубокий сон), не определится как мёртвое —
	// команды будут «уходить» в никуда, а фоновый читатель так и останется
	// висеть в чтении. Первая проба уходит по таймауту ОС (Windows:
	// KeepAliveTime, по умолчанию 2 часа), между пробами — 15 с.
	dialer := &net.Dialer{KeepAlive: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("wsx: нет соединения с %s: %w", host, err)
	}
	if scheme == "wss" {
		tlsCfg := &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12}
		if opts.InsecureSkipVerify {
			tlsCfg.InsecureSkipVerify = true // #nosec G402 — только ТВ в LAN, см. Options
		}
		tlsConn := tls.Client(conn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("wsx: TLS-рукопожатие с %s не удалось: %w", host, err)
		}
		conn = tlsConn
	}

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}

	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: не удалось получить случайные байты: %w", err)
	}
	key := base64.StdEncoding.EncodeToString(nonce)

	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: не удалось отправить рукопожатие: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(dl)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: ответ на рукопожатие не разобран: %w", err)
	}
	_ = resp.Body.Close()
	_ = conn.SetReadDeadline(time.Time{})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: %s ответил %s (ожидалось 101 Switching Protocols)", host, resp.Status)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: %s не подтвердил Upgrade: websocket", host)
	}
	want := computeAccept(key)
	if got := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); got != want {
		_ = conn.Close()
		return nil, fmt.Errorf("wsx: %s прислал неверный Sec-WebSocket-Accept", host)
	}

	return &Conn{conn: conn, br: br, closed: make(chan struct{}), client: true}, nil
}

// computeAccept — Sec-WebSocket-Accept = base64(sha1(key + GUID)).
func computeAccept(key string) string {
	sum := sha1.Sum(append([]byte(key), wsGUID...))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Close закрывает соединение (повторный вызов безопасен).
func (c *Conn) Close() error {
	c.closeMu.Do(func() {
		// Вежливо просим закрыться по протоколу, затем рвём TCP.
		_ = c.writeFrame(0x8, []byte{0x03, 0xe8}) // 1000 Normal Closure
		c.closeErr = c.conn.Close()
		close(c.closed)
	})
	return c.closeErr
}

// Done — канал закрытия соединения.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// LocalAddr — адрес локального конца (для логов).
func (c *Conn) LocalAddr() string { return c.conn.LocalAddr().String() }

// RemoteAddr — адрес другой стороны.
func (c *Conn) RemoteAddr() string { return c.conn.RemoteAddr().String() }

// SetReadDeadline ограничивает время ожидания следующего чтения
// (нужно для long-poll: без этого чтение зависнет навсегда).
func (c *Conn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

// WriteJSON отправляет объект как текстовый кадр с JSON.
func (c *Conn) WriteJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("wsx: не удалось закодировать сообщение: %w", err)
	}
	return c.writeFrame(0x1, payload)
}

// writeFrame пишет один кадр (opcode + длина + маскированная полезная нагрузка).
func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.closed:
		return ErrClosed
	default:
	}
	if len(payload) > maxFrame {
		return fmt.Errorf("wsx: кадр %d байт слишком большой", len(payload))
	}

	header := make([]byte, 0, 14)
	header = append(header, 0x80|opcode) // FIN + opcode
	// Бит MASK ставит только КЛИЕНТ (RFC 6455 §5.1: «The server MUST NOT mask
	// any frames sent to the client») — строгий клиент рвёт соединение на
	// маскированном серверном кадре (rev/3.md №3, rev/consensus.md F23).
	var maskBit byte
	if c.client {
		maskBit = 0x80
	}
	switch {
	case len(payload) < 126:
		header = append(header, maskBit|byte(len(payload)))
	case len(payload) < 1<<16:
		header = append(header, maskBit|126, byte(len(payload)>>8), byte(len(payload)))
	default:
		header = append(header, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(len(payload)))
		header = append(header, ext[:]...)
	}

	// Дедлайн записи — абсолютный, поэтому его обязательно снимать: иначе вторая
	// запись позже, чем через 10 с, сразу падала бы с i/o timeout. Для ТВ это
	// означало бы, что после первой команды все следующие не уходят.
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	defer func() { _ = c.conn.SetWriteDeadline(time.Time{}) }()

	if !c.client {
		// Серверные кадры уходят без маски: header + payload одним куском.
		buf := make([]byte, 0, len(header)+len(payload))
		buf = append(buf, header...)
		buf = append(buf, payload...)
		if _, err := c.conn.Write(buf); err != nil {
			return fmt.Errorf("wsx: не отправлен кадр: %w", err)
		}
		return nil
	}

	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return fmt.Errorf("wsx: не удалось получить маску: %w", err)
	}
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := c.conn.Write(header); err != nil {
		return fmt.Errorf("wsx: не отправлен заголовок кадра: %w", err)
	}
	if _, err := c.conn.Write(mask); err != nil {
		return fmt.Errorf("wsx: не отправлена маска: %w", err)
	}
	if _, err := c.conn.Write(masked); err != nil {
		return fmt.Errorf("wsx: не отправлены данные кадра: %w", err)
	}
	return nil
}

// ReadJSON читает следующее сообщение и разбирает его как JSON.
// Таймаут задаётся SetReadDeadline; по истечении вернётся ошибка с os.ErrDeadlineExceeded.
func (c *Conn) ReadJSON(v any) error {
	opcode, payload, err := c.readMessage()
	if err != nil {
		return err
	}
	if opcode != 0x1 && opcode != 0x2 {
		// ping/pong обрабатываются внутри readMessage; сюда не должно доходить.
		return fmt.Errorf("wsx: неожидаемый опкод 0x%x", opcode)
	}
	if err := json.Unmarshal(payload, v); err != nil {
		return fmt.Errorf("wsx: сообщение не является JSON: %w", err)
	}
	return nil
}

// readMessage читает кадры до финального, отвечая на ping и обрабатывая close.
func (c *Conn) readMessage() (byte, []byte, error) {
	var (
		first byte
		buf   []byte
	)
	for {
		select {
		case <-c.closed:
			return 0, nil, ErrClosed
		default:
		}
		var head [2]byte
		if _, err := io.ReadFull(c.br, head[:]); err != nil {
			return 0, nil, fmt.Errorf("wsx: чтение кадра: %w", err)
		}
		fin := head[0]&0x80 != 0
		opcode := head[0] & 0x0f
		masked := head[1]&0x80 != 0
		length := int64(head[1] & 0x7f)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, fmt.Errorf("wsx: чтение длины кадра: %w", err)
			}
			length = int64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, fmt.Errorf("wsx: чтение длины кадра: %w", err)
			}
			length = int64(binary.BigEndian.Uint64(ext[:]))
		}
		if length < 0 || length > maxFrame {
			return 0, nil, fmt.Errorf("wsx: кадр %d байт вне допустимого размера", length)
		}
		// Маска идёт ДО payload (RFC 6455 §5.2): читать её после payload —
		// разбирать любой маскированный кадр в мусор (rev/3.md №3,
		// rev/consensus.md F23). Кадры сервера обычно без маски, но клиентские
		// (и вообще любой peer) обязаны маскировать — поддерживаем оба вида.
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, fmt.Errorf("wsx: чтение маски кадра: %w", err)
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, fmt.Errorf("wsx: чтение данных кадра: %w", err)
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}

		switch opcode {
		case 0x8: // close
			_ = c.Close()
			return 0, nil, ErrClosed
		case 0x9: // ping — отвечаем pong тем же payload
			if err := c.writeFrame(0xa, payload); err != nil {
				return 0, nil, err
			}
			continue
		case 0xa: // pong — игнорируем
			continue
		case 0x0: // продолжение
			buf = append(buf, payload...)
			if !fin {
				continue
			}
			return first, buf, nil
		default:
			if len(buf) > 0 {
				// Новый опкод посреди фрагментированного сообщения — не наш случай.
				return 0, nil, fmt.Errorf("wsx: неподдерживаемая последовательность кадров (opcode 0x%x)", opcode)
			}
			first = opcode
			buf = payload
		}
		if fin {
			return first, buf, nil
		}
	}
}
