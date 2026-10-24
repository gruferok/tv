package version

import (
	"strings"
	"testing"
)

// Проверяем то, что гарантируем вызывающему коду: строка версии содержит все три
// составляющие, а UserAgent начинается с «orc/» — его видят TMDB и torznab.
func TestString(t *testing.T) {
	s := String()
	if s == "" {
		t.Fatal("String() вернул пусто")
	}
	for _, part := range []string{Version, Commit, Date} {
		if part == "" {
			t.Fatalf("составляющая версии пуста: %q", part)
		}
		if !strings.Contains(s, part) {
			t.Fatalf("String() = %q, нет составляющей %q", s, part)
		}
	}
}

func TestUserAgent(t *testing.T) {
	ua := UserAgent()
	if !strings.HasPrefix(ua, "orc/"+Version) {
		t.Fatalf("UserAgent() = %q, ожидалось начало «orc/%s»", ua, Version)
	}
	if !strings.Contains(ua, "local media server for Samsung Tizen TV") {
		t.Fatalf("UserAgent() = %q, нет описания проекта", ua)
	}
}
