package tvctl

import (
	"strings"
	"testing"

	"orc/internal/config"
)

// Токен от ТВ не должен добавлять параметры в URL (ревью 8, S8).
func TestWSURLEscapesToken(t *testing.T) {
	c := New(config.TV{IP: "192.168.1.5", Port: 8002, Token: "a&name=evil b"}, nil, nil)
	u := c.wsURL()
	if strings.Contains(u, "&name=evil") {
		t.Fatalf("токен не экранирован: %s", u)
	}
	if !strings.Contains(u, "token=a%26name%3Devil+b") {
		t.Fatalf("ожидался экранированный токен: %s", u)
	}
}
