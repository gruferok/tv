package tvctl

import (
	"context"
	"errors"
	"net"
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

// TestDefaultAppID — fallback AppID совпадает с config.xml и дефолтом конфига:
// старое OrcTv00.App уводило команды в несуществующее приложение
// (rev/3.md №11, rev/consensus.md F29).
func TestDefaultAppID(t *testing.T) {
	c := newClient(config.TV{})
	if c.cfg.AppID != "Jellyfin01.App" {
		t.Errorf("fallback AppID = %q, ожидалось Jellyfin01.App", c.cfg.AppID)
	}
	if c.cfg.AppID != config.Default().TV.AppID {
		t.Errorf("fallback %q не совпадает с дефолтом конфига %q", c.cfg.AppID, config.Default().TV.AppID)
	}
}

// TestBroadcastAddr — WOL уходит на настоящий broadcast подсети: раньше
// broadcast[3] |= 0xff бил не в тот байт для 16-байтового net.IP и годился
// только для /24 (rev/3.md №11, rev/consensus.md F29).
func TestBroadcastAddr(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		bits int
		want string
	}{
		{"обычный /24", "192.168.1.42", 24, "192.168.1.255"},
		{"/25 — вторая половина подсети", "192.168.1.200", 25, "192.168.1.255"},
		{"/25 — первая половина", "192.168.1.30", 25, "192.168.1.127"},
		{"/8", "10.0.5.7", 8, "10.255.255.255"},
		{"/16", "172.16.3.4", 16, "172.16.255.255"},
		{"/32 — только сам хост", "192.168.1.42", 32, "192.168.1.42"},
	}
	for _, c := range cases {
		// net.ParseIP возвращает 16-байтовую форму — именно она ломала старый код.
		ipnet := &net.IPNet{IP: net.ParseIP(c.ip), Mask: net.CIDRMask(c.bits, 32)}
		got := broadcastAddr(ipnet)
		if got == nil || got.String() != c.want {
			t.Errorf("%s: broadcastAddr(%s/%d) = %v, ожидалось %s", c.name, c.ip, c.bits, got, c.want)
		}
		// 4-байтовая форма того же адреса обязана давать тот же результат.
		ipnet4 := &net.IPNet{IP: net.ParseIP(c.ip).To4(), Mask: net.CIDRMask(c.bits, 32)}
		got4 := broadcastAddr(ipnet4)
		if got4 == nil || got4.String() != c.want {
			t.Errorf("%s (4-байтовый IP): broadcastAddr = %v, ожидалось %s", c.name, got4, c.want)
		}
	}
	if broadcastAddr(&net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)}) != nil {
		t.Error("IPv6 не должен давать broadcast-адрес для udp4")
	}
}

// TestAppPath — appId экранируется как сегмент пути (пробелы, слэши).
func TestAppPath(t *testing.T) {
	if got := appPath("Jellyfin01.App"); got != "applications/Jellyfin01.App" {
		t.Errorf("appPath(простое имя) = %q", got)
	}
	got := appPath("My App/1")
	if got != "applications/My%20App%2F1" {
		t.Errorf("appPath(спецсимволы) = %q, ожидалось applications/My%%20App%%2F1", got)
	}
}
