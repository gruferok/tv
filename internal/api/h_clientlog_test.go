package api

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSafeClientLogDetailRedactsSecrets(t *testing.T) {
	got := safeClientLogDetail(`{"mode":"direct","auth":{"token":"do-not-store"},"password":"also-secret","stream":"http://stream.example.invalid:8002/file?id=4&token=url-secret"}`)
	if got == "" {
		t.Fatal("валидный JSON не должен отбрасываться")
	}
	if strings.Contains(got, "do-not-store") || strings.Contains(got, "also-secret") || strings.Contains(got, "url-secret") {
		t.Fatalf("секрет остался в диагностическом журнале: %s", got)
	}
	if !strings.Contains(got, `"token":"***"`) {
		t.Fatalf("token не замаскирован: %s", got)
	}
}

func TestSafeDiagnosticTextRemovesURLSecrets(t *testing.T) {
	got := safeDiagnosticText("AVPlay failed at http://user:pass@stream.example.invalid:8002/file?id=4&token=url-secret")
	for _, secret := range []string{"user:pass", "url-secret", "?id=4"} {
		if strings.Contains(got, secret) {
			t.Fatalf("секрет или query остался в тексте диагностики: %s", got)
		}
	}
}

func TestSafeClientLogDetailRejectsFreeText(t *testing.T) {
	if got := safeClientLogDetail("arbitrary console output with a possible secret"); got != "" {
		t.Fatalf("произвольный текст не должен попадать в постоянный лог: %q", got)
	}
}

// TestCutTextKeepsValidUTF8 — обрезка журнала клиента ТВ не должна резать руну.
// Прежняя проверка смотрела только последний байт и оставляла начальный байт
// многобайтовой последовательности: cutText("яяя", 3) давал "\xd1\x8f\xd1…",
// то есть битый UTF-8 в журнале и ромбики в морде.
func TestCutTextKeepsValidUTF8(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"яяя", 3, "я…"}, // 2-байтовые буквы: обрезаем по границе руны
		{"яяя", 4, "яя…"},
		{"яяя", 2, "я…"},
		{"abc", 2, "ab…"},
		{"🎬🎬", 5, "🎬…"}, // 4-байтовая эмодзи
		{"коротко", 100, "коротко"},
		{"  пробелы  ", 5, "пр…"}, // срез в байтах: п(2)+р(2)+начало «о» → откат до «пр»
	}
	for _, c := range cases {
		got := cutText(c.in, c.n)
		if got != c.want {
			t.Errorf("cutText(%q, %d) = %q, ожидалось %q", c.in, c.n, got, c.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("cutText(%q, %d) вернул битый UTF-8: % x", c.in, c.n, got)
		}
	}
	// Обрезка по всем n: ни один результат не должен быть битым.
	long := "Сессия не открылась: AVPlay вернул ошибку 04"
	for n := 1; n < len(long); n++ {
		if got := cutText(long, n); !utf8.ValidString(got) {
			t.Fatalf("cutText(n=%d) = % x — битый UTF-8", n, got)
		}
	}
}
