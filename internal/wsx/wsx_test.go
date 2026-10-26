package wsx

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"
)

// newPipeConn собирает пару соединённых Conn поверх net.Pipe без HTTP-рукопожатия.
func newPipeConn() (*Conn, *Conn) {
	a, b := net.Pipe()
	ca := &Conn{
		conn:   a,
		br:     bufio.NewReaderSize(a, 4096),
		bw:     bufio.NewWriterSize(a, 4096),
		closed: make(chan struct{}),
	}
	cb := &Conn{
		conn:   b,
		br:     bufio.NewReaderSize(b, 4096),
		bw:     bufio.NewWriterSize(b, 4096),
		closed: make(chan struct{}),
	}
	return ca, cb
}

// TestReadMaskedFrame — по RFC 6455 §5.2 4-байтовый ключ маски идёт сразу после
// длины и ПЕРЕД payload. Раньше readMessage сначала читал payload, а потом маску:
// первые 4 байта маски съедались как данные, а последние 4 байта данных — как маска.
func TestReadMaskedFrame(t *testing.T) {
	client, peer := newPipeConn()
	defer client.Close()
	defer peer.Close()

	want := `{"event":"ms.channel.connect","data":{"token":"12345678"}}`
	errCh := make(chan error, 1)
	go func() {
		errCh <- peer.WriteText(want) // writeFrame пишет маскированный кадр (бит 0x80 + 4 байта маски + XOR-данные)
	}()

	got, err := client.ReadText(2 * time.Second)
	if err != nil {
		t.Fatalf("ReadText на маскированном кадре: %v", err)
	}
	if werr := <-errCh; werr != nil {
		t.Fatalf("WriteText: %v", werr)
	}
	if got != want {
		t.Fatalf("ReadText = %q, ожидалось %q", got, want)
	}
}

// TestReadUnmaskedExtendedFrame — сервер ТВ шлёт немаскированные кадры, в том числе
// длиннее 125 байт (расширенная 16-битная длина 126).
func TestReadUnmaskedExtendedFrame(t *testing.T) {
	client, peer := newPipeConn()
	defer client.Close()
	defer peer.Close()

	want := strings.Repeat("A", 300)
	go func() {
		var frame bytes.Buffer
		frame.WriteByte(0x80 | 0x1) // FIN + text
		frame.WriteByte(126)        // без маски, 16-битная длина
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(len(want)))
		frame.Write(ext[:])
		frame.WriteString(want)
		_, _ = peer.conn.Write(frame.Bytes())
	}()

	got, err := client.ReadText(2 * time.Second)
	if err != nil {
		t.Fatalf("ReadText(300 байт): %v", err)
	}
	if got != want {
		t.Fatalf("длина ответа = %d, ожидалось %d", len(got), len(want))
	}
}
