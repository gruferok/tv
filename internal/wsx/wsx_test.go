package wsx

import (
	"bufio"
	"net"
	"testing"
	"time"
)

// maskedServerFrame собирает текстовый кадр с маской (как его отправил бы
// нестандартный сервер): заголовок, 4 байта маски, маскированная нагрузка.
func maskedServerFrame(payload []byte, mask [4]byte) []byte {
	out := []byte{0x81, 0x80 | byte(len(payload))}
	out = append(out, mask[:]...)
	for i, b := range payload {
		out = append(out, b^mask[i%4])
	}
	return out
}

func TestReadMessageUnmasksServerFrame(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	c := &Conn{conn: client, br: bufio.NewReader(client), closed: make(chan struct{})}

	want := []byte(`{"ok":true}`)
	go func() {
		_ = server.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, _ = server.Write(maskedServerFrame(want, [4]byte{0x11, 0x22, 0x33, 0x44}))
	}()

	var got map[string]bool
	if err := c.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if !got["ok"] {
		t.Fatalf("неверная распаковка: %v", got)
	}
}
