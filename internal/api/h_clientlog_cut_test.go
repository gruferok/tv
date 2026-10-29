package api

import (
	"testing"
	"unicode/utf8"
)

// TestCutTextKeepsValidUTF8 — обрезка не должна оставлять «полусимвол».
//
// Регрессия (ревью 6/7, rev/2.md X-14): проверка хвоста считала корректным
// последний байт 0xC0-0xFF, а это начало многобайтовой последовательности —
// в JSON попадал битый UTF-8 (и в веб-панель, и в постоянный журнал).
func TestCutTextKeepsValidUTF8(t *testing.T) {
	cases := []struct {
		in    string
		limit int
		want  string
	}{
		{"Дюна.2021", 3, "Д…"},
		{"Дюна.2021", 2, "Д…"},
		{"Дюна.2021", 4, "Дю…"},
		{"Дюна.2021", 100, "Дюна.2021"},
		{"abc", 2, "ab…"},
	}
	for _, c := range cases {
		got := cutText(c.in, c.limit)
		if !utf8.ValidString(got) {
			t.Errorf("cutText(%q, %d) = %q — невалидный UTF-8", c.in, c.limit, got)
		}
		if got != c.want {
			t.Errorf("cutText(%q, %d) = %q, ожидалось %q", c.in, c.limit, got, c.want)
		}
	}
}

// TestCutTextKeepsEmoji — эмодзи (4 байта) тоже не должны резаться пополам.
func TestCutTextKeepsEmoji(t *testing.T) {
	// Лимиты — это размеры полей журнала, поэтому режем по байтам; важно, что
	// символ не остаётся «половинчатым».
	got := cutText("👋 привет", 3)
	if !utf8.ValidString(got) {
		t.Fatalf("cutText вернул невалидный UTF-8: %q", got)
	}
	if got != "…" {
		t.Fatalf("cutText(\"👋 привет\", 3) = %q, ожидалось только многоточие", got)
	}
	got = cutText("👋 привет", 4)
	if got != "👋…" {
		t.Fatalf("cutText(\"👋 привет\", 4) = %q, ожидалось \"👋…\"", got)
	}
}
