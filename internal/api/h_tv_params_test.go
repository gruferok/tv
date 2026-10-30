package api

import (
	"net/url"
	"testing"
)

// TestParseSince — мусор в ?since= и перебор больше потолка должны давать 400,
// а не тихий 0: тихий 0 заставлял приложение на ТВ получить всю очередь команд
// заново и повторить уже выполненные действия (панель жмёт одно — ТВ мигает
// серией прошлых команд).
func TestParseSince(t *testing.T) {
	ok := map[string]int64{"": 0, "0": 0, "7": 7, "1000000": 1000000}
	for raw, want := range ok {
		got, err := parseSince(raw)
		if err != nil {
			t.Errorf("parseSince(%q) вернул ошибку: %v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("parseSince(%q) = %d, ожидалось %d", raw, got, want)
		}
	}
	bad := []string{"abc", "1.5", "-3", "1000001", "9999999999", "1e6", " ", "0x10"}
	for _, raw := range bad {
		if raw == " " {
			if got, err := parseSince(raw); err != nil || got != 0 {
				t.Errorf("parseSince(%q) = %d, %v; пробелы — это «не передано»", raw, got, err)
			}
			continue
		}
		got, err := parseSince(raw)
		if err == nil {
			t.Errorf("parseSince(%q) = %d без ошибки, ожидался 400", raw, got)
			continue
		}
		if err.Status != 400 {
			t.Errorf("parseSince(%q): статус %d, ожидался 400", raw, err.Status)
		}
		if got != 0 {
			t.Errorf("parseSince(%q) вернул %d вместе с ошибкой", raw, got)
		}
	}
}

// TestRemoteKeyTimes — число повторов нажатия: 0 — одно нажатие, потолок 20,
// отрицательное и перебор — ошибка. Раньше times уходил в TVCtl.Key как есть,
// и запрос с миллионом повторов держал канал ТВ.
func TestRemoteKeyTimes(t *testing.T) {
	cases := map[int]int{0: 1, 1: 1, 5: 5, 20: 20}
	for in, want := range cases {
		got, err := remoteKeyTimes(in)
		if err != nil {
			t.Errorf("remoteKeyTimes(%d) вернул ошибку: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("remoteKeyTimes(%d) = %d, ожидалось %d", in, got, want)
		}
	}
	for _, in := range []int{-1, 21, 1000, 1000000} {
		if got, err := remoteKeyTimes(in); err == nil || err.Status != 400 {
			t.Errorf("remoteKeyTimes(%d) = %d, %v; ожидался 400", in, got, err)
		}
	}
}

// TestRemoteBrowserURL — только http/https с хостом; file:, javascript:, data:
// и логин/пароль в адресе отклоняются. Раньше принимался любой непустой url,
// и через панель можно было открыть на большом экране локальный файл или
// выполнить скрипт в контексте страницы.
func TestRemoteBrowserURL(t *testing.T) {
	// Адреса из TEST-NET-1 (RFC 5737): это входные данные проверки, а не
	// настоящий адрес ПК — реальные ссылки orc собирает из адреса запроса.
	good := []string{
		"http://192.0.2.10:8002/ui",
		"https://example.com/path?q=1",
		"HTTP://Example.COM",
	}
	for _, raw := range good {
		got, err := remoteBrowserURL(raw)
		if err != nil {
			t.Errorf("remoteBrowserURL(%q) вернул ошибку: %v", raw, err)
			continue
		}
		u, perr := url.Parse(got)
		if perr != nil || u.Scheme == "" || u.Host == "" {
			t.Errorf("remoteBrowserURL(%q) = %q — не полный адрес", raw, got)
		}
	}
	bad := []string{
		"",
		"file:///mnt/usb/secret.txt",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"ftp://example.com/x",
		"http://user:pass@example.com/",
		"http:///no-host",
		"not a url at all",
	}
	for _, raw := range bad {
		if got, err := remoteBrowserURL(raw); err == nil {
			t.Errorf("remoteBrowserURL(%q) = %q без ошибки, ожидался 400", raw, got)
		} else if err.Status != 400 {
			t.Errorf("remoteBrowserURL(%q): статус %d, ожидался 400", raw, err.Status)
		}
	}
}
