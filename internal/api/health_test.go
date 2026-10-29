package api

import (
	"errors"
	"fmt"
	"testing"

	"orc/internal/torrent"
)

// TestTorrentStatus — /health не различал «мотор лежит» и «мотор отвечает с ошибкой»:
// условие err.Error() != "" истинно для любой ненулевой ошибки, поэтому «down»
// не выставлялся никогда (находки 2, 7, 10).
func TestTorrentStatus(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"жив", nil, "ok"},
		{"порт закрыт", torrent.ErrNotRunning, "down"},
		{"обёрнутая ошибка порта", fmt.Errorf("%w: connection refused", torrent.ErrNotRunning), "down"},
		{"ответил ошибкой", errors.New("500 internal"), "degraded"},
		{"метаданные не готовы", torrent.ErrNotReady, "degraded"},
	}
	for _, c := range cases {
		if got := torrentStatus(c.err); got != c.want {
			t.Errorf("%s: torrentStatus(%v) = %q, ожидалось %q", c.name, c.err, got, c.want)
		}
	}
}
