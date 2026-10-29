package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
	if got := bearer(mk(http.MethodGet, "http://x/api/v1/art/x.jpg", "")); got != "" {
		t.Fatalf("ожидался пустой токен, получено %q", got)
	}
}

// TestAuthMWEmptyTokenIsNotOpenAccess — авторизация включена, а токена нет:
// запрос НЕ должен проходить без проверки.
//
// Регрессия (ревью 6 §1 / 8 §3.2 / 9, rev/2.md X-4): условие
// «Auth.Disabled || Auth.Token == ""» пропускало любой запрос, пока токен пуст —
// а именно в этот момент (между обнулением и записью) и происходила ротация.
func TestAuthMWEmptyTokenIsNotOpenAccess(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = false
	cfg.Auth.Token = ""
	srv := New(&Deps{Cfg: cfg})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	// Запрос с адреса своей сети: при auth.allowLanOnly (по умолчанию) запросы
	// из «интернета» отбрасываются раньше проверки токена.
	req.RemoteAddr = "192.168.1.50:5555"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d, ожидался 503 (токен не настроен — API не должен быть открыт)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "токен доступа не настроен") {
		t.Fatalf("непонятный ответ: %s", rec.Body.String())
	}
}

// TestAuthMWDisabledStillOpens — явный auth.disabled по-прежнему открывает API.
func TestAuthMWDisabledStillOpens(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.Token = ""
	srv := New(&Deps{Cfg: cfg})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("при auth.disabled=true API не должен отвечать 503: %s", rec.Body.String())
	}
}

// TestAuthMWRequiresToken — с токеном запрос без заголовка отклоняется (401).
func TestAuthMWRequiresToken(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = false
	cfg.Auth.Token = "секретный-токен"
	srv := New(&Deps{Cfg: cfg})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.RemoteAddr = "192.168.1.50:5555"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("код %d, ожидался 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.RemoteAddr = "192.168.1.50:5555"
	req.Header.Set("Authorization", "Bearer секретный-токен")
	rec = httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("с верным токеном ожидался не 401: %s", rec.Body.String())
	}
}
