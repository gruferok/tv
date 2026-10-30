package tvctl

import (
	"context"
	"errors"
	"strings"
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
	if got := newClient(config.TV{IP: "x"}).KeyDelay(); got != KeyGap {
		t.Errorf("KeyDelay по умолчанию = %v, ожидалось %v", got, KeyGap)
	}
	if got := newClient(config.TV{IP: "x", KeyDelayMs: 250}).KeyDelay(); got != 250*time.Millisecond {
		t.Errorf("KeyDelay(250) = %v, ожидалось 250ms", got)
	}
	if got := newClient(config.TV{IP: "x", KeyDelayMs: -5}).KeyDelay(); got != KeyGap {
		t.Errorf("KeyDelay(-5) = %v, ожидался дефолт %v", got, KeyGap)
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
	if c.Configured() || c.Token() != "" || c.KeyDelay() != KeyGap {
		t.Fatal("nil-клиент должен возвращать нулевые значения")
	}
	c.SetToken("x") // не паника
}

// C19: адрес для браузера ТВ. Панель — LAN-инструмент, но `javascript:`/`file:`
// браузер ТВ исполнил бы в своём контексте, поэтому схемы — только http/https.
func TestNormalizeBrowserURL(t *testing.T) {
	ok := []struct{ in, want string }{
		{"example.com", "http://example.com"},
		{"example.com:8000/page?x=1", "http://example.com:8000/page?x=1"},
		{"https://ya.ru/a?b=c", "https://ya.ru/a?b=c"},
		{"HTTPS://YA.RU/X", "https://YA.RU/X"},
		{"  http://192.168.1.10:8000/  ", "http://192.168.1.10:8000/"},
	}
	for _, c := range ok {
		got, err := NormalizeBrowserURL(c.in)
		if err != nil {
			t.Errorf("NormalizeBrowserURL(%q) = ошибка %v, ожидалось %q", c.in, err, c.want)
			continue
		}
		if got != c.want {
			t.Errorf("NormalizeBrowserURL(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}

	bad := []string{
		"javascript:alert(1)",
		"JavaScript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<script>alert(1)</script>",
		"ftp://example.com/x",
		"http://",
		"",
		"   ",
		"http://example.com/\x01",
		"http://example.com/" + strings.Repeat("a", maxBrowserURLLen),
	}
	for _, in := range bad {
		got, err := NormalizeBrowserURL(in)
		if err == nil {
			t.Errorf("NormalizeBrowserURL(%q) = %q без ошибки, ожидался отказ", in, got)
			continue
		}
		if !errors.Is(err, ErrBadInput) {
			t.Errorf("NormalizeBrowserURL(%q): ошибка %v не ErrBadInput — API ответит 503 вместо 400", in, err)
		}
	}
}

// C19: appId уходит в URL REST-запроса к ТВ, поэтому «..» и «/» — это уже не
// appId, а попытка перенаправить запрос на другой маршрут ТВ.
func TestNormalizeAppID(t *testing.T) {
	if got, err := NormalizeAppID("  OrcTv00.App  "); err != nil || got != "OrcTv00.App" {
		t.Fatalf("NormalizeAppID(OrcTv00.App) = %q, %v", got, err)
	}
	for _, in := range []string{"", "   ", "../../admin", "a/b", "a?b", "a#b", "a%2e", "a\\b", strings.Repeat("x", 129)} {
		if got, err := NormalizeAppID(in); err == nil {
			t.Errorf("NormalizeAppID(%q) = %q без ошибки, ожидался отказ", in, got)
		} else if !errors.Is(err, ErrBadInput) {
			t.Errorf("NormalizeAppID(%q): ошибка %v не ErrBadInput", in, err)
		}
	}
}

// C19: предел нажатий. Раньше значение молча урезалось до 20 в клиенте —
// панель считала, что отправила всё.
func TestClampKeyTimes(t *testing.T) {
	cases := []struct{ in, want int }{
		{-5, 1}, {0, 1}, {1, 1}, {7, 7}, {MaxKeyTimes, MaxKeyTimes}, {MaxKeyTimes + 1, MaxKeyTimes}, {100000, MaxKeyTimes},
	}
	for _, c := range cases {
		if got := ClampKeyTimes(c.in); got != c.want {
			t.Errorf("ClampKeyTimes(%d) = %d, ожидалось %d", c.in, got, c.want)
		}
	}
}
