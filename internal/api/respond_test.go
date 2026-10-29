package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestParsePositiveIntNoMillionCap — `since` (курсор long-poll) растёт со
// временем; раньше число больше 1 000 000 молча отбрасывалось в 0, и панель
// повторно доставляла уже исполненные команды (rev/3.md №20, F28).
func TestParsePositiveIntNoMillionCap(t *testing.T) {
	cases := []struct {
		in   string
		want int
		err  bool
	}{
		{"1000001", 1000001, false},
		{"1234567890123", 1234567890123, false},
		{"0", 0, false},
		{"", 0, true},
		{"-5", 0, true},
		{"12a", 0, true},
	}
	for _, c := range cases {
		got, err := parsePositiveInt(c.in)
		if (err != nil) != c.err {
			t.Errorf("parsePositiveInt(%q): err = %v, ожидалось ошибки=%v", c.in, err, c.err)
			continue
		}
		if !c.err && got != c.want {
			t.Errorf("parsePositiveInt(%q) = %d, ожидалось %d", c.in, got, c.want)
		}
	}
}

// TestQueryIntSinceUncapped — queryInt с max=0 (случай `since` в h_tv) не
// зажимает и не теряет значения выше 1e6.
func TestQueryIntSinceUncapped(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tv/keys?since=2000000", nil)
	if got := queryInt(req, "since", 0, 0, 0); got != 2000000 {
		t.Errorf("since = %d, ожидалось 2000000", got)
	}
	// Именованные параметры с max по-прежнему ограничиваются.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/library?limit=999", nil)
	if got := queryInt(req, "limit", 20, 1, 100); got != 100 {
		t.Errorf("limit = %d, ожидалось 100 (кламп max)", got)
	}
}

// TestCutTextUTF8 — обрезка не режет многобайтовый символ: раньше признак
// utf8ValidTail был инвертирован и cutText("яяя", 3) возвращал битые байты
// (rev/3.md №15, rev/consensus.md F28).
func TestCutTextUTF8(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"яяя", 3, "я…"},
		{"яяя", 6, "яяя"},
		{"abcdef", 3, "abc…"},
		{"привет", 4, "пр…"},
		{"привет", 6, "при…"},
		{"", 5, ""},
	}
	for _, c := range cases {
		got := cutText(c.in, c.n)
		if got != c.want {
			t.Errorf("cutText(%q, %d) = %q, ожидалось %q", c.in, c.n, got, c.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("cutText(%q, %d) = %q — не валидный UTF-8", c.in, c.n, got)
		}
	}
}

// TestErrInternalHidesReason — сырой текст ошибки (пути, адреса) не попадает
// в тело ответа: только понятная фраза, причина — в журнал (F28).
func TestErrInternalHidesReason(t *testing.T) {
	s := &Server{d: &Deps{}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	s.writeError(rec, req, errInternal(errors.New(`dial tcp C:\Users\secret\data: connectex failed`)))
	body := rec.Body.String()
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("HTTP %d, ожидалось 500", rec.Code)
	}
	if strings.Contains(body, "secret") || strings.Contains(body, "connectex") {
		t.Errorf("в ответ ушла техническая причина: %s", body)
	}
	if !strings.Contains(body, "внутренняя ошибка") {
		t.Errorf("нет понятной фразы: %s", body)
	}
}

// TestStatusRecorderUnwrap — за обёрткой виден настоящий ResponseWriter
// (http.ResponseController: Flush/Hijack для long-poll) — rev/3.md №13, F28.
func TestStatusRecorderUnwrap(t *testing.T) {
	inner := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: inner, status: http.StatusOK}
	if got := rec.Unwrap(); got != inner {
		t.Error("Unwrap() не вернул исходный ResponseWriter")
	}
}
