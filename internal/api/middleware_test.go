package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

// TestIsMediaPath — токен в query разрешён только там, где заголовок
// Authorization физически невозможен: AVPlay (поток/субтитры), background-image
// (постер), Range-файл. Всё остальное — через заголовок, иначе токен утекает
// в историю и Referer (ревью 10, п.8.2).
func TestIsMediaPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/api/v1/hls/abc/master.m3u8", true},
		{"/api/v1/hls/abc/seg-1.ts", true},
		{"/api/v1/subs/f_1.srt", true},
		{"/api/v1/art/poster.jpg", true},
		{"/api/v1/file/f_1", true},
		{"/api/v1/health", false},
		{"/api/v1/config", false},
		{"/api/v1/torrents", false},
		{"/api/v1/files", false},
		{"/api/v1/admin/logs", false},
		// Похожие, но чужие пути: префикс должен совпадать целиком, с «/».
		{"/api/v1/hlsx/abc", false},
		{"/api/v1/artifacts/x", false},
		{"/api/v1/file", false},
	}
	for _, c := range cases {
		if got := isMediaPath(c.path); got != c.want {
			t.Fatalf("isMediaPath(%q) = %v, ожидалось %v", c.path, got, c.want)
		}
	}
}

// TestBearer — приоритет заголовка, query только для GET и только для медиа-путей.
func TestBearer(t *testing.T) {
	mk := func(method, target, header string) *http.Request {
		r, err := http.NewRequest(method, target, nil)
		if err != nil {
			t.Fatalf("не удалось создать запрос: %v", err)
		}
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		return r
	}

	if got := bearer(mk(http.MethodGet, "http://x/api/v1/config", "Bearer abc")); got != "abc" {
		t.Fatalf("заголовок не разобран: %q", got)
	}
	// Регистр схемы не важен, лишние пробелы срезаются.
	if got := bearer(mk(http.MethodGet, "http://x/api/v1/config", "bearer  abc ")); got != "abc" {
		t.Fatalf("схема Bearer разобрана неверно: %q", got)
	}
	// Медиа-путь: query принимается.
	if got := bearer(mk(http.MethodGet, "http://x/api/v1/hls/abc/seg-1.ts?token=abc", "")); got != "abc" {
		t.Fatalf("query-токен медиа-пути не принят: %q", got)
	}
	// Не медиа-путь: query игнорируется даже при GET.
	if got := bearer(mk(http.MethodGet, "http://x/api/v1/config?token=abc", "")); got != "" {
		t.Fatalf("query-токен принят для обычного API: %q", got)
	}
	// Запись и удаление — только заголовок.
	if got := bearer(mk(http.MethodPut, "http://x/api/v1/hls/abc/seg-1.ts?token=abc", "")); got != "" {
		t.Fatalf("query-токен принят для %s: %q", http.MethodPut, got)
	}
	// Заголовок главнее query.
	if got := bearer(mk(http.MethodGet, "http://x/api/v1/art/x.jpg?token=bad", "Bearer good")); got != "good" {
		t.Fatalf("заголовок не имеет приоритета: %q", got)
	}
	// Пустой заголовок без query.
	if got := bearer(mk(http.MethodGet, "http://127.0.0.1/api/v1/art/x.jpg", "")); got != "" {
		t.Fatalf("ожидался пустой токен, получено %q", got)
	}
}

func TestStatusRecorderUnwrapAndLoopbackXFF(t *testing.T) {
	inner := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: inner, status: http.StatusOK}
	if rec.Unwrap() != inner {
		t.Fatal("statusRecorder.Unwrap() должен возвращать исходный ResponseWriter")
	}

	cfg := config.Default()
	cfg.Auth.AllowLanOnly = true
	srv := New(&Deps{Cfg: cfg})

	cases := []struct {
		name   string
		remote string
		xff    string
		xri    string
		want   bool
	}{
		{"прямой loopback", "127.0.0.1:50000", "", "", true},
		{"loopback прокси из LAN", "127.0.0.1:50000", "192.168.1.60, 127.0.0.1", "", true},
		{"loopback прокси с внешним XFF", "127.0.0.1:50000", "203.0.113.7", "", false},
		{"loopback прокси со смешанным XFF", "127.0.0.1:50000", "192.168.1.60, 203.0.113.7", "", false},
		{"loopback прокси с внешним X-Real-IP", "[::1]:50000", "", "203.0.113.7", false},
		{"внешний клиент с поддельным LAN XFF", "203.0.113.7:50000", "192.168.1.60", "", false},
		{"LAN-клиент с произвольным XFF (не доверяем XFF вне loopback)", "192.168.1.60:50000", "203.0.113.7", "", true},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.RemoteAddr = tc.remote
		if tc.xff != "" {
			req.Header.Set("X-Forwarded-For", tc.xff)
		}
		if tc.xri != "" {
			req.Header.Set("X-Real-IP", tc.xri)
		}
		if got := srv.clientAllowed(req); got != tc.want {
			t.Errorf("%s: clientAllowed=%v, ожидалось %v", tc.name, got, tc.want)
		}
	}
}
