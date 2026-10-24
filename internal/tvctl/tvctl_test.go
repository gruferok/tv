package tvctl

import (
	"context"
	"errors"
	"testing"
	"time"

	"orc/internal/config"
)

// Клиент уровня ТВ: проверяем то, что не требует сети, — конфигурацию, токен
// паринга и задержку между клавишами. Ошибка в задержке означает, что ТВ
// начнёт терять нажатия (он не любит очередь).

func newClient(cfg config.TV) *Client {
	return New(cfg, nil, nil)
}

func TestConfigured(t *testing.T) {
	if newClient(config.TV{}).Configured() {
		t.Error("пустой tv.ip не должен считаться настроенным ТВ")
	}
	if !newClient(config.TV{IP: "192.168.1.60"}).Configured() {
		t.Error("заданный tv.ip должен считаться настроенным ТВ")
	}
	// Пробелы — это не адрес: без TrimSpace « » прошёл бы как настроенный.
	if newClient(config.TV{IP: "   "}).Configured() {
		t.Error("tv.ip из пробелов не должен считаться адресом")
	}
}

func TestKeyNotConfigured(t *testing.T) {
	c := newClient(config.TV{})
	// Без адреса ТВ команды уровня ТВ недоступны — и это должно быть ErrNotConfigured,
	// а не попытка достучаться до 0.0.0.0.
	err := c.Key(context.Background(), "KEY_VOLUP", 1, 0)
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Key без tv.ip = %v, ожидался ErrNotConfigured", err)
	}
}

func TestKeyDelay(t *testing.T) {
	// Дефолт — когда в конфиге ничего не указано.
	if got := newClient(config.TV{IP: "x"}).KeyDelay(); got != keyGap {
		t.Errorf("KeyDelay по умолчанию = %v, ожидалось %v", got, keyGap)
	}
	if got := newClient(config.TV{IP: "x", KeyDelayMs: 250}).KeyDelay(); got != 250*time.Millisecond {
		t.Errorf("KeyDelay(250) = %v, ожидалось 250ms", got)
	}
	if got := newClient(config.TV{IP: "x", KeyDelayMs: -5}).KeyDelay(); got != keyGap {
		t.Errorf("KeyDelay(-5) = %v, ожидался дефолт %v", got, keyGap)
	}
}

// Токен паринга: панель показывает «Нужен токен» по нему же, а main сохраняет
// его в конфиг через колбэк — проверяем оба пути.
func TestTokenAndCallback(t *testing.T) {
	var saved []string
	c := New(config.TV{IP: "192.168.1.60"}, nil, func(tok string) { saved = append(saved, tok) })
	if c.Token() != "" {
		t.Errorf("Token() = %q до паринга, ожидалось пусто", c.Token())
	}
	c.SetToken("  abc123  ")
	if c.Token() != "abc123" {
		t.Errorf("Token() = %q, ожидалось обрезанное «abc123»", c.Token())
	}
	if len(saved) != 1 || saved[0] != "abc123" {
		t.Fatalf("колбэк сохранения = %v, ожидалось [abc123]", saved)
	}
	// Повторный SetToken с тем же значением не должен дёргать main зря.
	c.SetToken("abc123")
	if len(saved) != 1 {
		t.Fatalf("колбэк вызван %d раз(а) на неизменившемся токене", len(saved))
	}
}

func TestNilClientSafe(t *testing.T) {
	// Клиент опционален (TV.TVCtl == nil отвечает 501) — nil не должен паниковать.
	var c *Client
	if c.Configured() || c.Token() != "" || c.KeyDelay() != keyGap {
		t.Fatal("nil-клиент должен возвращать нулевые значения")
	}
	c.SetToken("x") // не паника
}
