package tvctl

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"orc/internal/config"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// fakeWS принимает рукопожатие WebSocket и держит соединение открытым.
func fakeWS(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		key := r.Header.Get("Sec-WebSocket-Key")
		sum := sha1.Sum([]byte(key + wsGUID))
		accept := base64.StdEncoding.EncodeToString(sum[:])
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
		_ = buf.Flush()
		time.Sleep(2 * time.Second)
	}))
}

// Два одновременных ensureConn не должны открывать два соединения и закрывать
// одно из них под ногами у другого (ревью 8, S7).
func TestEnsureConnDialsOnce(t *testing.T) {
	var hits int32
	srv := fakeWS(t, &hits)
	defer srv.Close()

	host, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	c := New(config.TV{IP: host, Port: port}, nil, nil)

	var wg sync.WaitGroup
	conns := make([]interface{}, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			conn, err := c.ensureConn(context.Background())
			errs[i] = err
			conns[i] = conn
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("ensureConn[%d]: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("рукопожатий = %d, want 1", got)
	}
}
