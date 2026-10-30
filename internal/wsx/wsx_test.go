package wsx

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Тесты поднимают НАСТОЯЩИЙ WebSocket-сервер на стандартной библиотеке
// (рукопожатие RFC 6455 + кадры) и проверяют клиента против него. Мок-заглушка
// здесь не годится: именно рукопожатие и разбор кадров — то, где клиент
// ломается на живом ТВ (Samsung Remote API) и на CDP Chrome.

// wsAcceptRFC — Sec-WebSocket-Accept по RFC 6455 §4.2.2.
//
// Реализация в тесте намеренно НЕ зовёт computeAccept из пакета: иначе ошибка
// в computeAccept была бы согласована с такой же ошибкой на стороне сервера,
// и тест остался бы зелёным. Здесь формула взята прямо из RFC.
func wsAcceptRFC(key string) string {
	const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	sum := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// wsPeer — серверная сторона соединения: сырой сокет и буфер после
// рукопожатия.
type wsPeer struct {
	conn net.Conn
	br   *bufio.Reader
}

// wsServerOpts — как именно сервер отвечает на рукопожатие (для негативных
// тестов).
type wsServerOpts struct {
	badAccept   bool // ответить с неверным Sec-WebSocket-Accept
	noUpgrade   bool // не слать заголовок Upgrade
	plainStatus bool // ответить обычным HTTP-статусом вместо 101
	forbidden   bool // отдать 403 вместо рукопожатия
}

// wsHandler работает после рукопожатия, в отдельной горутине: внутри него
// проверки делаем через t.Errorf (Fatal из горутины теста запрещён).
type wsHandler func(t *testing.T, p *wsPeer, req *http.Request)

// startWSServer поднимает сервер на 127.0.0.1 и возвращает ws://-адрес.
func startWSServer(t *testing.T, opts wsServerOpts, handle wsHandler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		t.Cleanup(func() { _ = c.Close() })
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			t.Errorf("сервер не разобрал запрос рукопожатия: %v", err)
			return
		}
		if opts.forbidden {
			_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
			return
		}
		if opts.plainStatus {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
			return
		}
		key := req.Header.Get("Sec-WebSocket-Key")
		if key == "" {
			t.Errorf("в запросе рукопожатия нет Sec-WebSocket-Key")
			return
		}
		accept := wsAcceptRFC(key)
		if opts.badAccept {
			accept = "AAAAAAAAAAAAAAAAAAAAAAAAAAA="
		}
		resp := "HTTP/1.1 101 Switching Protocols\r\n"
		if !opts.noUpgrade {
			resp += "Upgrade: websocket\r\nConnection: Upgrade\r\n"
		}
		resp += "Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
		if _, err := io.WriteString(c, resp); err != nil {
			t.Errorf("сервер не отправил ответ рукопожатия: %v", err)
			return
		}
		if handle != nil {
			handle(t, &wsPeer{conn: c, br: br}, req)
		}
	}()
	return "ws://" + ln.Addr().String() + "/ws"
}

// wsWriteFrame пишет серверный кадр (сервер кадры НЕ маскирует — RFC 6455 §5.1).
func wsWriteFrame(w io.Writer, fin bool, opcode byte, payload []byte) error {
	head := []byte{opcode}
	if fin {
		head[0] |= 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, byte(n))
	case n < 1<<16:
		head = append(head, 126, byte(n>>8), byte(n))
	default:
		head = append(head, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, ext[:]...)
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// wsReadFrame читает клиентский кадр и снимает маску (клиент обязан маскировать).
func wsReadFrame(r io.Reader) (opcode byte, payload []byte, masked bool, err error) {
	var head [2]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return 0, nil, false, err
	}
	opcode = head[0] & 0x0f
	masked = head[1]&0x80 != 0
	n := int64(head[1] & 0x7f)
	switch n {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, false, err
		}
		n = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, false, err
		}
		n = int64(binary.BigEndian.Uint64(ext[:]))
	}
	// Порядок по RFC 6455 §5.2: заголовок → [расширенная длина] →
	// ключ маски → payload. Ключ маски идёт ДО данных, иначе сдвиг на 4 байта.
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, false, err
		}
	}
	body := make([]byte, n)
	if _, err = io.ReadFull(r, body); err != nil {
		return 0, nil, false, err
	}
	if masked {
		for i := range body {
			body[i] ^= mask[i%4]
		}
	}
	return opcode, body, masked, nil
}

// dialWS поднимает сервер и подключается к нему клиентом.
func dialWS(t *testing.T, opts wsServerOpts, handle wsHandler) *Conn {
	t.Helper()
	addr := startWSServer(t, opts, handle)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, addr, Options{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestComputeAcceptRFCVector — контрольный вектор из RFC 6455 §1.3: по ключу
// клиента сервер обязан вернуть ровно этот accept.
func TestComputeAcceptRFCVector(t *testing.T) {
	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	const want = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	if got := computeAccept(key); got != want {
		t.Errorf("computeAccept(%q) = %q, ожидалось %q", key, got, want)
	}
}

// TestHandshakeRequest — клиент шлёт корректное рукопожатие: метод, путь,
// заголовки Upgrade/Connection/Version и Sec-WebSocket-Key.
func TestHandshakeRequest(t *testing.T) {
	type observed struct {
		method string
		path   string
		header http.Header
	}
	got := make(chan observed, 1)
	addr := startWSServer(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		got <- observed{method: req.Method, path: req.URL.Path, header: req.Header}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, addr, Options{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	select {
	case o := <-got:
		if o.method != "GET" {
			t.Errorf("метод рукопожатия: %q, ожидался GET", o.method)
		}
		if o.path != "/ws" {
			t.Errorf("путь рукопожатия: %q, ожидался /ws", o.path)
		}
		if v := o.header.Get("Upgrade"); !strings.EqualFold(v, "websocket") {
			t.Errorf("Upgrade: %q, ожидался websocket", v)
		}
		if v := o.header.Get("Connection"); !strings.Contains(strings.ToLower(v), "upgrade") {
			t.Errorf("Connection: %q, ожидалось Upgrade", v)
		}
		if v := o.header.Get("Sec-WebSocket-Version"); v != "13" {
			t.Errorf("Sec-WebSocket-Version: %q, ожидалось 13", v)
		}
		if v := o.header.Get("Sec-WebSocket-Key"); v == "" {
			t.Error("в рукопожатии нет Sec-WebSocket-Key")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("сервер не увидел запрос рукопожатия")
	}
}

// TestHandshakeAndEcho — полный круг: клиент читает JSON от сервера и
// отправляет JSON, сервер получает кадр с размаскированным payload.
func TestHandshakeAndEcho(t *testing.T) {
	type clientFrame struct {
		opcode  byte
		payload []byte
		masked  bool
	}
	frames := make(chan clientFrame, 4)
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		if err := wsWriteFrame(p.conn, true, 0x1, []byte(`{"ok":true}`)); err != nil {
			t.Errorf("сервер не отправил кадр: %v", err)
			return
		}
		opcode, payload, masked, err := wsReadFrame(p.br)
		if err != nil {
			t.Errorf("сервер не прочитал кадр клиента: %v", err)
			return
		}
		frames <- clientFrame{opcode: opcode, payload: payload, masked: masked}
	})

	var got map[string]bool
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if !got["ok"] {
		t.Fatalf("прочитано %+v, ожидалось ok=true", got)
	}
	if err := c.WriteJSON(map[string]string{"cmd": "ms.remote.control"}); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	select {
	case f := <-frames:
		if f.opcode != 0x1 {
			t.Errorf("клиент отправил opcode 0x%x, ожидался 0x1 (текст)", f.opcode)
		}
		if !f.masked {
			t.Errorf("кадр клиента пришёл без маски — RFC 6455 §5.1 требует маски")
		}
		var sent map[string]string
		if err := json.Unmarshal(f.payload, &sent); err != nil {
			t.Fatalf("payload клиента не JSON: %v (%q)", err, f.payload)
		}
		if sent["cmd"] != "ms.remote.control" {
			t.Errorf("payload клиента: %+v", sent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("сервер не получил кадр клиента")
	}
}

// TestClientFramesAlwaysMasked — все кадры клиента (включая большие, где
// длина кодируется двумя и тремя байтами) маскируются.
func TestClientFramesAlwaysMasked(t *testing.T) {
	type frameInfo struct {
		masked  bool
		payload []byte
	}
	frames := make(chan frameInfo, 4)
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		for i := 0; i < 3; i++ {
			opcode, payload, masked, err := wsReadFrame(p.br)
			if err != nil {
				t.Errorf("сервер не прочитал кадр %d: %v", i, err)
				return
			}
			if opcode != 0x1 {
				t.Errorf("кадр %d: opcode 0x%x, ожидался 0x1", i, opcode)
			}
			frames <- frameInfo{masked: masked, payload: payload}
		}
	})

	sizes := []int{10, 200, 70000} // <126, 16-битная длина, 64-битная длина
	for _, n := range sizes {
		if err := c.WriteJSON(map[string]string{"n": strings.Repeat("я", n)}); err != nil {
			t.Fatalf("WriteJSON (%d байт): %v", n, err)
		}
	}
	for i, n := range sizes {
		select {
		case f := <-frames:
			if !f.masked {
				t.Errorf("кадр %d (%d байт) пришёл без маски", i, n)
			}
			var sent map[string]string
			if err := json.Unmarshal(f.payload, &sent); err != nil {
				t.Fatalf("кадр %d: payload не JSON: %v", i, err)
			}
			// Длину считаем по рунам: кириллица в UTF-8 занимает 2 байта, а
			// JSON-экранирование (\uXXXX) — 6 байт на руну.
			if got := utf8.RuneCountInString(sent["n"]); got != n {
				t.Errorf("кадр %d: длина поля %d рун, ожидалось %d", i, got, n)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("сервер не получил кадр %d", i)
		}
	}
}

// TestFragmentedMessageAssembled — фрагментированное сообщение (текст +
// продолжение) собирается клиентом целиком.
func TestFragmentedMessageAssembled(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		if err := wsWriteFrame(p.conn, false, 0x1, []byte(`{"a":`)); err != nil {
			t.Errorf("фрагмент 1: %v", err)
			return
		}
		if err := wsWriteFrame(p.conn, true, 0x0, []byte(`7}`)); err != nil {
			t.Errorf("фрагмент 2: %v", err)
		}
	})

	var got map[string]int
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got["a"] != 7 {
		t.Fatalf("собрано %+v, ожидалось a=7", got)
	}
}

// TestPingAnsweredWithPong — пинг сервера клиент отвечает понгом с тем же
// payload, а затем читает следующее сообщение (пинг не должен его съесть).
func TestPingAnsweredWithPong(t *testing.T) {
	type pong struct {
		opcode  byte
		payload []byte
	}
	pongs := make(chan pong, 1)
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		if err := wsWriteFrame(p.conn, true, 0x9, []byte("ping-payload")); err != nil {
			t.Errorf("пинг: %v", err)
			return
		}
		if err := wsWriteFrame(p.conn, true, 0x1, []byte(`{"pong":true}`)); err != nil {
			t.Errorf("текст: %v", err)
			return
		}
		opcode, payload, _, err := wsReadFrame(p.br)
		if err != nil {
			t.Errorf("сервер не прочитал ответ клиента: %v", err)
			return
		}
		pongs <- pong{opcode: opcode, payload: payload}
	})

	var got map[string]bool
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if !got["pong"] {
		t.Fatalf("прочитано %+v, ожидалось pong=true", got)
	}
	select {
	case p := <-pongs:
		if p.opcode != 0xa {
			t.Errorf("ответ на ping: opcode 0x%x, ожидался 0xa (pong)", p.opcode)
		}
		if string(p.payload) != "ping-payload" {
			t.Errorf("payload pong: %q, ожидался %q", p.payload, "ping-payload")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("клиент не ответил на ping")
	}
}

// TestPongIgnored — серверный понг клиент проглатывает и продолжает читать.
func TestPongIgnored(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		if err := wsWriteFrame(p.conn, true, 0xa, []byte("pong")); err != nil {
			t.Errorf("понг: %v", err)
			return
		}
		if err := wsWriteFrame(p.conn, true, 0x1, []byte(`{"after":1}`)); err != nil {
			t.Errorf("текст: %v", err)
		}
	})

	var got map[string]int
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got["after"] != 1 {
		t.Fatalf("прочитано %+v, ожидалось after=1", got)
	}
}

// TestCloseFrameEndsRead — close-кадр сервера завершает чтение с ErrClosed.
func TestCloseFrameEndsRead(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		// 1000 Normal Closure
		_ = wsWriteFrame(p.conn, true, 0x8, []byte{0x03, 0xe8})
	})

	var got map[string]any
	err := c.ReadJSON(&got)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("ReadJSON после close: %v, ожидался ErrClosed", err)
	}
}

// TestReadJSONRejectsNonJSON — текстовый кадр без разбираемого JSON даёт
// понятную ошибку, а не молчание.
func TestReadJSONRejectsNonJSON(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		_ = wsWriteFrame(p.conn, true, 0x1, []byte("не json"))
	})

	var got map[string]any
	err := c.ReadJSON(&got)
	if err == nil {
		t.Fatal("ReadJSON принял не-JSON")
	}
	if !strings.Contains(err.Error(), "JSON") {
		t.Errorf("ошибка не про JSON: %v", err)
	}
}

// TestDialRejectsBadScheme — клиент принимает только ws:// и wss://.
func TestDialRejectsBadScheme(t *testing.T) {
	_, err := Dial(context.Background(), "http://127.0.0.1:1/x", Options{})
	if err == nil {
		t.Fatal("Dial принял схему http://")
	}
	if !strings.Contains(err.Error(), "схема") {
		t.Errorf("ошибка не про схему: %v", err)
	}
}

// TestDialRejectsEmptyHost — адрес без хоста отвергается до попытки сети.
func TestDialRejectsEmptyHost(t *testing.T) {
	_, err := Dial(context.Background(), "ws://", Options{})
	if err == nil {
		t.Fatal("Dial принял адрес без хоста")
	}
	if !strings.Contains(err.Error(), "хоста") {
		t.Errorf("ошибка не про отсутствие хоста: %v", err)
	}
}

// TestDialRejectsUnreachable — недоступный адрес даёт ошибку соединения, а не
// панику и не зависание.
func TestDialRejectsUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // порт свободен → соединение отвергнуто
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, "ws://"+addr, Options{}); err == nil {
		t.Fatal("Dial удался на закрытый порт")
	}
}

// TestDialRejectsNonUpgradeResponse — сервер, ответивший обычным HTTP, не
// считается WebSocket-сервером.
func TestDialRejectsNonUpgradeResponse(t *testing.T) {
	addr := startWSServer(t, wsServerOpts{plainStatus: true}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, addr, Options{})
	if err == nil {
		t.Fatal("Dial принял ответ 200 OK")
	}
	if !strings.Contains(err.Error(), "101") {
		t.Errorf("ошибка не упоминает 101: %v", err)
	}
}

// TestDialRejectsForbidden — 403 вместо рукопожатия: ошибка с кодом ответа.
func TestDialRejectsForbidden(t *testing.T) {
	addr := startWSServer(t, wsServerOpts{forbidden: true}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, addr, Options{})
	if err == nil {
		t.Fatal("Dial принял ответ 403")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("ошибка не упоминает 403: %v", err)
	}
}

// TestDialRejectsWrongAccept — сервер с неверным Sec-WebSocket-Accept не
// считается WebSocket-сервером (иначе можно подключиться к чужому сервису).
func TestDialRejectsWrongAccept(t *testing.T) {
	addr := startWSServer(t, wsServerOpts{badAccept: true}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, addr, Options{})
	if err == nil {
		t.Fatal("Dial принял неверный Sec-WebSocket-Accept")
	}
	if !strings.Contains(err.Error(), "Accept") {
		t.Errorf("ошибка не про Sec-WebSocket-Accept: %v", err)
	}
}

// TestDialRejectsMissingUpgradeHeader — без Upgrade: websocket рукопожатие не
// состоялось.
func TestDialRejectsMissingUpgradeHeader(t *testing.T) {
	addr := startWSServer(t, wsServerOpts{noUpgrade: true}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, addr, Options{})
	if err == nil {
		t.Fatal("Dial принял ответ без Upgrade: websocket")
	}
	if !strings.Contains(err.Error(), "Upgrade") {
		t.Errorf("ошибка не про Upgrade: %v", err)
	}
}

// TestWriteAfterCloseFails — после закрытия писать нельзя: ErrClosed.
func TestWriteAfterCloseFails(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, nil)
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := c.WriteJSON(map[string]int{"x": 1}); !errors.Is(err, ErrClosed) {
		t.Errorf("WriteJSON после Close: %v, ожидался ErrClosed", err)
	}
}

// TestDoneClosedAfterClose — канал Done закрывается при закрытии соединения.
func TestDoneClosedAfterClose(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, nil)
	select {
	case <-c.Done():
		t.Fatal("Done закрыт до Close")
	default:
	}
	_ = c.Close()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done не закрылся после Close")
	}
}

// TestReadDeadline — SetReadDeadline ограничивает ожидание: по истечении
// времени чтение падает с ошибкой дедлайна, а не висит вечно.
func TestReadDeadline(t *testing.T) {
	c := dialWS(t, wsServerOpts{}, func(t *testing.T, p *wsPeer, req *http.Request) {
		// сервер молчит
		<-time.After(30 * time.Second)
	})

	if err := c.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	var got map[string]any
	err := c.ReadJSON(&got)
	if err == nil {
		t.Fatal("ReadJSON не упал по дедлайну")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("ошибка не про дедлайн: %v", err)
	}
}
