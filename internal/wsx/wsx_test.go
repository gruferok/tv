package wsx

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

// Тесты проверяют КАДРЫ по проводу (RFC 6455 §5.2): маска идёт до payload,
// клиент маскирует, сервер — нет. Кадры строятся вручную, независимо от
// тестируемого кода, иначе баг писателя зеркалился бы в читателе.

// rawFrame — тестовый конструктор кадра «как его видит провод».
type rawFrame struct {
	fin     bool
	opcode  byte
	masked  bool
	payload []byte
}

func (f rawFrame) bytes() []byte {
	b := []byte{f.opcode}
	if f.fin {
		b[0] |= 0x80
	}
	var maskBit byte
	if f.masked {
		maskBit = 0x80
	}
	n := len(f.payload)
	switch {
	case n < 126:
		b = append(b, maskBit|byte(n))
	case n < 1<<16:
		b = append(b, maskBit|126, byte(n>>8), byte(n))
	default:
		b = append(b, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		b = append(b, ext[:]...)
	}
	if f.masked {
		key := []byte{0x11, 0x22, 0x33, 0x44}
		b = append(b, key...)
		for i, v := range f.payload {
			b = append(b, v^key[i%4])
		}
		return b
	}
	return append(b, f.payload...)
}

// readRawFrame — тестовый читатель кадра: возвращает opcode, флаг маски и
// payload, РАЗМАСКИРОВАННЫЙ тем же ключом (маска — до payload, §5.2).
func readRawFrame(r io.Reader) (opcode byte, masked bool, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return 0, false, nil, err
	}
	opcode = head[0] & 0x0f
	masked = head[1]&0x80 != 0
	length := int(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return 0, false, nil, err
		}
		length = int(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return 0, false, nil, err
		}
		length = int(binary.BigEndian.Uint64(ext[:]))
	}
	var key []byte
	if masked {
		key = make([]byte, 4)
		if _, err = io.ReadFull(r, key); err != nil {
			return 0, false, nil, err
		}
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, false, nil, err
	}
	for i := range payload {
		if masked {
			payload[i] ^= key[i%4]
		}
	}
	return opcode, masked, payload, nil
}

// newPipePair — соединение через net.Pipe: «клиент» (client=true, как Dial) и
// «сервер» (client=false, как Conn с другой стороны). Чтобы увидеть кадры
// стороны X, читаем из КОННЕКТОРА ДРУГОЙ стороны: клиент пишет в a, читается
// из server.conn; сервер пишет в b, читается из client.conn.
func newPipePair(t *testing.T) (client, server *Conn) {
	t.Helper()
	a, b := net.Pipe()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	_ = b.SetDeadline(time.Now().Add(5 * time.Second))
	client = &Conn{conn: a, br: bufio.NewReader(a), closed: make(chan struct{}), client: true}
	server = &Conn{conn: b, br: bufio.NewReader(b), closed: make(chan struct{})}
	t.Cleanup(func() {
		// Не через Close(): протокольный close-кадр без читателя на net.Pipe
		// завис бы до дедлайна записи.
		_ = a.Close()
		_ = b.Close()
	})
	return client, server
}

// TestReadMessageMaskedFrame — маскированный кадр (так пишет любой клиент,
// включая браузер на ТВ) обязан разбираться: маска — ДО payload (§5.2).
// Раньше маска читалась после payload — разбор превращался в мусор
// (rev/3.md №3, rev/consensus.md F23).
func TestReadMessageMaskedFrame(t *testing.T) {
	client, server := newPipePair(t)
	go func() {
		_, _ = server.conn.Write(rawFrame{fin: true, opcode: 0x1, masked: true, payload: []byte(`{"a":1}`)}.bytes())
	}()
	var v struct {
		A int `json:"a"`
	}
	if err := client.ReadJSON(&v); err != nil {
		t.Fatalf("маскированный кадр не разобран: %v", err)
	}
	if v.A != 1 {
		t.Errorf("payload исказился: a = %d, ожидалось 1", v.A)
	}
}

// TestReadMessageUnmaskedFrame — кадр без маски (так пишет сервер) читается.
func TestReadMessageUnmaskedFrame(t *testing.T) {
	client, server := newPipePair(t)
	go func() {
		_, _ = server.conn.Write(rawFrame{fin: true, opcode: 0x1, masked: false, payload: []byte(`{"a":2}`)}.bytes())
	}()
	var v struct {
		A int `json:"a"`
	}
	if err := client.ReadJSON(&v); err != nil {
		t.Fatalf("кадр без маски не разобран: %v", err)
	}
	if v.A != 2 {
		t.Errorf("payload исказился: a = %d, ожидалось 2", v.A)
	}
}

// TestFragmentedWithControlBetween — фрагментированное сообщение собирается,
// управляющий кадр (ping) между фрагментами не сбивает сборку и на него уходит
// pong (RFC 6455 §5.4).
func TestFragmentedWithControlBetween(t *testing.T) {
	client, server := newPipePair(t)
	go func() {
		_, _ = server.conn.Write(rawFrame{fin: false, opcode: 0x1, masked: true, payload: []byte(`{"msg":"Hel`)}.bytes())
		_, _ = server.conn.Write(rawFrame{fin: true, opcode: 0x9, masked: true, payload: []byte("xy")}.bytes())
		_, _ = server.conn.Write(rawFrame{fin: false, opcode: 0x0, masked: true, payload: []byte(`lo wo`)}.bytes())
		_, _ = server.conn.Write(rawFrame{fin: true, opcode: 0x0, masked: true, payload: []byte(`rld"}`)}.bytes())
	}()
	// pong пишется в пир синхронно внутри readMessage — читаем его фоном,
	// иначе net.Pipe (без буфера) устроит взаимную блокировку. Клиент пишет
	// в a, поэтому pong виден на server.conn.
	pongCh := make(chan []byte, 1)
	go func() {
		op, masked, payload, err := readRawFrame(server.conn)
		if err != nil {
			pongCh <- nil
			return
		}
		if op != 0xa || !masked {
			pongCh <- nil
			return
		}
		pongCh <- payload
	}()
	var v struct {
		Msg string `json:"msg"`
	}
	if err := client.ReadJSON(&v); err != nil {
		t.Fatalf("фрагментированное сообщение не собрано: %v", err)
	}
	if v.Msg != "Hello world" {
		t.Errorf("собранное сообщение = %q, ожидалось %q", v.Msg, "Hello world")
	}
	select {
	case p := <-pongCh:
		if string(p) != "xy" {
			t.Errorf("pong payload = %q, ожидалось %q", string(p), "xy")
		}
	case <-time.After(3 * time.Second):
		t.Error("pong не пришёл")
	}
}

// TestWriteFrameClientMasks — клиентские кадры маскируются (§5.1: MUST).
func TestWriteFrameClientMasks(t *testing.T) {
	client, server := newPipePair(t)
	done := make(chan error, 1)
	go func() { done <- client.WriteJSON(map[string]int{"a": 3}) }()
	opcode, masked, payload, err := readRawFrame(server.conn)
	if err != nil {
		t.Fatalf("кадр не прочитан: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if opcode != 0x1 {
		t.Errorf("opcode = 0x%x, ожидалось 0x1", opcode)
	}
	if !masked {
		t.Error("клиентский кадр без маски — нарушение RFC 6455 §5.1")
	}
	var v map[string]int
	if err := json.Unmarshal(payload, &v); err != nil || v["a"] != 3 {
		t.Errorf("payload после снятия маски = %s (err %v)", payload, err)
	}
}

// TestWriteFrameServerUnmasked — серверные кадры БЕЗ маски (§5.1: MUST NOT):
// раньше writeFrame маскировал всегда, строгий клиент рвал бы соединение
// (rev/3.md №3, rev/consensus.md F23).
func TestWriteFrameServerUnmasked(t *testing.T) {
	client, server := newPipePair(t)
	done := make(chan error, 1)
	go func() { done <- server.WriteJSON(map[string]int{"a": 4}) }()
	opcode, masked, payload, err := readRawFrame(client.conn)
	if err != nil {
		t.Fatalf("кадр не прочитан: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if opcode != 0x1 {
		t.Errorf("opcode = 0x%x, ожидалось 0x1", opcode)
	}
	if masked {
		t.Error("серверный кадр маскирован — нарушение RFC 6455 §5.1")
	}
	var v map[string]int
	if err := json.Unmarshal(payload, &v); err != nil || v["a"] != 4 {
		t.Errorf("payload = %s (err %v)", payload, err)
	}
}

// TestRoundTrip — сообщение в обе стороны доходит без искажений (XOR маски
// обратим только при точном совпадении порядка байт).
func TestRoundTrip(t *testing.T) {
	client, server := newPipePair(t)
	go func() { _ = client.WriteJSON(map[string]string{"from": "client"}) }()
	go func() { _ = server.WriteJSON(map[string]string{"from": "server"}) }()
	var gotC, gotS map[string]string
	if err := server.ReadJSON(&gotS); err != nil {
		t.Fatalf("сервер не принял сообщение клиента: %v", err)
	}
	if err := client.ReadJSON(&gotC); err != nil {
		t.Fatalf("клиент не принял сообщение сервера: %v", err)
	}
	if gotS["from"] != "client" {
		t.Errorf("сервер получил %v", gotS)
	}
	if gotC["from"] != "server" {
		t.Errorf("клиент получил %v", gotC)
	}
}
