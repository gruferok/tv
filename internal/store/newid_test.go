package store

import (
	"strings"
	"testing"
)

// TestNewIDIsLongAndUnique — 128 бит вместо 32: на 32 битах вероятность
// совпадения становится заметной уже на тысячах записей, а совпавший id — это
// молчаливая перезапись чужой строки в БД (и попадание чужого клиента в чужую
// сессию просмотра).
func TestNewIDIsLongAndUnique(t *testing.T) {
	id := NewID("s")
	prefix, hexPart, ok := strings.Cut(id, "_")
	if !ok || prefix != "s" {
		t.Fatalf("NewID = %q, ожидался префикс s_", id)
	}
	if len(hexPart) != 32 {
		t.Errorf("длина идентификатора %d hex-символов, ожидалось 32 (128 бит)", len(hexPart))
	}
	if strings.Trim(hexPart, "0123456789abcdef") != "" {
		t.Errorf("идентификатор не hex: %q", id)
	}

	seen := make(map[string]struct{}, 20000)
	for i := 0; i < 20000; i++ {
		v := NewID("f")
		if _, dup := seen[v]; dup {
			t.Fatalf("дубликат идентификатора на %d-й итерации: %q", i, v)
		}
		seen[v] = struct{}{}
	}
}
