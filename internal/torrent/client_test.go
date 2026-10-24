package torrent

import "testing"

// hashFromMagnet — из magnet-ссылки достаём info-hash, по которому потом ищем
// раздачу в TorrServer. Тихо вернуть "" здесь означает «кнопка „на ТВ“ не
// сработает», поэтому проверяем и успех, и отказы.
func TestHashFromMagnet(t *testing.T) {
	cases := []struct {
		name, magnet, want string
	}{
		{"обычная", "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF12&dn=test", "abcdef0123456789abcdef0123456789abcdef12"},
		{"заглавные приводятся к нижнему", "magnet:?xt=urn:btih:DEADBEEF", "deadbeef"},
		{"URN в другом регистре", "magnet:?xt=URN:BTIH:deadbeef", "deadbeef"},
		{"лишние параметры", "magnet:?tr=http://t&xt=urn:btih:abc123&dn=x", "abc123"},
		{"не magnet", "https://example.com/file.mkv", ""},
		{"без xt", "magnet:?dn=test", ""},
		{"другой urn", "magnet:?xt=urn:sha1:abcdef", ""},
		{"пустой xt", "magnet:?xt=", ""},
		{"пустая строка", "", ""},
	}
	for _, c := range cases {
		if got := hashFromMagnet(c.magnet); got != c.want {
			t.Errorf("%s: hashFromMagnet(%q) = %q, ожидалось %q", c.name, c.magnet, got, c.want)
		}
	}
}

func TestMax64(t *testing.T) {
	cases := []struct {
		a, b, want int64
	}{
		{1, 2, 2}, {2, 1, 2}, {0, 0, 0}, {-5, 3, 3}, {3, -5, 3}, {-1, -2, -1},
	}
	for _, c := range cases {
		if got := max64(c.a, c.b); got != c.want {
			t.Errorf("max64(%d, %d) = %d, ожидалось %d", c.a, c.b, got, c.want)
		}
	}
}

func TestMax64Int(t *testing.T) {
	if got := max64Int(4, 9); got != 9 {
		t.Errorf("max64Int(4, 9) = %d, ожидалось 9", got)
	}
	if got := max64Int(9, 4); got != 9 {
		t.Errorf("max64Int(9, 4) = %d, ожидалось 9", got)
	}
	if got := max64Int(0, -1); got != 0 {
		t.Errorf("max64Int(0, -1) = %d, ожидалось 0", got)
	}
}
