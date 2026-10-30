package wsx

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// miniServer — минимальный WebSocket-сервер (только то, что нужно тестам):
// рукопожатие, отправка кадров, чтение клиентских кадров (маскированных).
type miniServer struct {
	ln   net.Listener
	conn net.Conn
	br   *bufio.Reader
}

func startMiniServer(t *testing.T) *miniServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ms := &miniServer{ln: ln}
	t.Cleanup(func() {
		_ = ln.Close()
		if ms.conn != nil {
			_ = ms.conn.Close()
		}
	})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		ms.conn = c
		ms.br = bufio.NewReader(c)
		req, err := http.ReadRequest(ms.br)
		if err != nil {
			return
		}
		key := req.Header.Get("Sec-WebSocket-Key")
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: "+computeAccept(key)+"\r\n\r\n")
	}()
	return ms
}

func (ms *miniServer) url() string { return "ws://" + ms.ln.Addr().String() }

// sendFrame пишет серверный (немаскированный) кадр.
func (ms *miniServer) sendFrame(fin bool, opcode byte, payload []byte) error {
	head := []byte{opcode, 0}
	if fin {
		head[0] |= 0x80
	}
	n := len(payload)
	switch {
	case n <= 125:
		head[1] = byte(n)
	case n <= 0xffff:
		head[1] = 126
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		head = append(head, ext[:]...)
	default:
		head[1] = 127
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, ext[:]...)
	}
	if _, err := ms.conn.Write(head); err != nil {
		return err
	}
	_, err := ms.conn.Write(payload)
	return err
}

// sendMaskedFrame — кадр с выставленным флагом маски (нарушение для сервера).
func (ms *miniServer) sendMaskedFrame(opcode byte, payload []byte) error {
	head := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	mask := []byte{1, 2, 3, 4}
	head = append(head, mask...)
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	head = append(head, masked...)
	_, err := ms.conn.Write(head)
	return err
}

// readClientFrame читает кадр клиента (он обязан быть маскированным).
func (ms *miniServer) readClientFrame(t *testing.T) (byte, []byte) {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(ms.br, head[:]); err != nil {
		t.Fatalf("чтение кадра клиента: %v", err)
	}
	opcode := head[0] & 0x0f
	n := int(head[1] & 0x7f)
	if n == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(ms.br, ext[:]); err != nil {
			t.Fatalf("длина: %v", err)
		}
		n = int(binary.BigEndian.Uint16(ext[:]))
	}
	if head[1]&0x80 == 0 {
		t.Fatalf("клиентский кадр пришёл без маски")
	}
	var mask [4]byte
	if _, err := io.ReadFull(ms.br, mask[:]); err != nil {
		t.Fatalf("маска: %v", err)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(ms.br, payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return opcode, payload
}

func dialMini(t *testing.T) (*Conn, *miniServer) {
	t.Helper()
	ms := startMiniServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, ms.url(), Options{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, ms
}

// Базовый обмен текстовым кадром: WS-клиент обязан маскировать свои кадры.
func TestConnRoundTrip(t *testing.T) {
	c, ms := dialMini(t)
	if err := ms.sendFrame(true, 0x1, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("sendFrame: %v", err)
	}
	var got map[string]bool
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if !got["ok"] {
		t.Fatalf("получено %+v", got)
	}
	if err := c.WriteJSON(map[string]string{"hello": "тв"}); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	opcode, payload := ms.readClientFrame(t)
	if opcode != 0x1 {
		t.Fatalf("клиент отправил opcode 0x%x, ожидался 0x1", opcode)
	}
	if !strings.Contains(string(payload), "тв") {
		t.Fatalf("payload клиента: %q", payload)
	}
}

// C22: маска серверного кадра — нарушение RFC 6455 §5.1. Раньше разбор читал
// payload раньше маски и «съезжал» на 4 байта вместо явной ошибки.
func TestMaskedServerFrameRejected(t *testing.T) {
	c, ms := dialMini(t)
	if err := ms.sendMaskedFrame(0x1, []byte(`{"x":1}`)); err != nil {
		t.Fatalf("sendMaskedFrame: %v", err)
	}
	var got map[string]any
	err := c.ReadJSON(&got)
	if err == nil {
		t.Fatalf("кадр с маской принят: %+v", got)
	}
	if !strings.Contains(err.Error(), "маск") {
		t.Fatalf("ошибка не про маску: %v", err)
	}
}

// C22: суммарное сообщение из фрагментов ограничено, а не только отдельный кадр.
func TestFragmentedMessageLimit(t *testing.T) {
	c, ms := dialMini(t)
	/* Отправляем 8 МиБ + 8 МиБ + 1 байт: предел срабатывает на третьем
	   фрагменте. Пишем из горутины — после отказа клиент перестаёт читать, и
	   синхронная запись 17 МиБ могла бы заблокироваться навсегда. */
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := make([]byte, 8<<20)
		_ = ms.sendFrame(false, 0x1, chunk)
		_ = ms.sendFrame(false, 0x0, chunk)
		_ = ms.sendFrame(true, 0x0, []byte("x"))
	}()
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, got, err := c.readMessage()
	<-done
	if err == nil {
		t.Fatalf("сообщение размером > %d принято (%d байт)", maxMessage, len(got))
	}
	if !strings.Contains(err.Error(), "сообщение больше") {
		t.Fatalf("ошибка не про предел сообщения: %v", err)
	}
}

// Фрагментированный текст в пределах лимита собирается целиком.
func TestFragmentedMessageAssembled(t *testing.T) {
	c, ms := dialMini(t)
	if err := ms.sendFrame(false, 0x1, []byte(`{"a":`)); err != nil {
		t.Fatalf("фрагмент 1: %v", err)
	}
	if err := ms.sendFrame(true, 0x0, []byte(`1}`)); err != nil {
		t.Fatalf("фрагмент 2: %v", err)
	}
	var got map[string]int
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got["a"] != 1 {
		t.Fatalf("собрано %+v", got)
	}
}

// Ping от сервера → клиент отвечает pong с тем же payload.
func TestPingAnsweredWithPong(t *testing.T) {
	c, ms := dialMini(t)
	if err := ms.sendFrame(true, 0x9, []byte("ping")); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := ms.sendFrame(true, 0x1, []byte(`{"pong":true}`)); err != nil {
		t.Fatalf("текст: %v", err)
	}
	var got map[string]bool
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	opcode, payload := ms.readClientFrame(t)
	if opcode != 0xa || string(payload) != "ping" {
		t.Fatalf("ответ opcode 0x%x payload %q, ожидался pong/ping", opcode, payload)
	}
}

// Управляющий кадр больше 125 байт — нарушение RFC 6455 §5.5.
func TestOversizedControlFrameRejected(t *testing.T) {
	c, ms := dialMini(t)
	if err := ms.sendFrame(true, 0x9, make([]byte, 200)); err != nil {
		t.Fatalf("ping 200 байт: %v", err)
	}
	var got map[string]any
	err := c.ReadJSON(&got)
	if err == nil {
		t.Fatalf("управляющий кадр 200 байт принят")
	}
	if !strings.Contains(err.Error(), "управляющий") {
		t.Fatalf("ошибка не про управляющий кадр: %v", err)
	}
}
