package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/torrent"
)

// stubEngine — заглушка torrent.Engine: из интерфейса тестам нужен только Health,
// остальные методы достаются встраиванием интерфейса и паникуют при вызове.
type stubEngine struct {
	torrent.Engine
	healthErr error
}

func (s *stubEngine) Health(context.Context) error { return s.healthErr }

// TestTorrentUnreachable — классификация «мотор не отвечает» vs «отвечает с ошибкой».
func TestTorrentUnreachable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"conn refused оборачивает ErrNotRunning", fmt.Errorf("%w: dial tcp", torrent.ErrNotRunning), true},
		{"чистый ErrNotRunning", torrent.ErrNotRunning, true},
		{"таймаут ожидания", context.DeadlineExceeded, true},
		{"ошибка HTTP от мотора", errors.New("torrserver вернул 500: oops"), false},
		{"сбой разбора ответа", errors.New("torrserver: не удалось разобрать ответ"), false},
		{"нет ошибки", nil, false},
	}
	for _, c := range cases {
		if got := torrentUnreachable(c.err); got != c.want {
			t.Errorf("%s: torrentUnreachable(%v) = %v, ожидалось %v", c.name, c.err, got, c.want)
		}
	}
}

// TestHealthStatuses — светофор /health и код ответа: down → 503 (docs/08 §2).
// Раньше «down» был недостижим (err.Error() != "" давало всегда degraded) и 503
// не возвращался никогда (rev/3.md №7, rev/9.md R9-11, rev/consensus.md F12).
func TestHealthStatuses(t *testing.T) {
	cfg := config.Default()
	cases := []struct {
		name     string
		engine   torrent.Engine
		wantHTTP int
		wantTS   string
	}{
		{"мотора нет в конфиге — unknown", nil, http.StatusOK, "unknown"},
		{"мотор здоров — ok", &stubEngine{}, http.StatusOK, "ok"},
		{"мотор не запущен — down и 503", &stubEngine{healthErr: fmt.Errorf("%w: connection refused", torrent.ErrNotRunning)}, http.StatusServiceUnavailable, "down"},
		{"мотор молчит — down и 503", &stubEngine{healthErr: context.DeadlineExceeded}, http.StatusServiceUnavailable, "down"},
		{"мотор отвечает с ошибкой — degraded", &stubEngine{healthErr: errors.New("torrserver вернул 500")}, http.StatusOK, "degraded"},
	}
	for _, c := range cases {
		s := &Server{d: &Deps{Cfg: cfg, Torrent: c.engine}, startedAt: time.Now()}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		s.handleHealth(rec, req)
		if rec.Code != c.wantHTTP {
			t.Errorf("%s: HTTP %d, ожидалось %d", c.name, rec.Code, c.wantHTTP)
		}
		var body HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: тело не разобралось: %v", c.name, err)
		}
		if body.TorrServer != c.wantTS {
			t.Errorf("%s: torrserver = %q, ожидалось %q", c.name, body.TorrServer, c.wantTS)
		}
	}
}

// TestTVProfileBudgetHint — подсказка считает бюджет от РЕАЛЬНОГО maxLinkMbps
// профиля, а не от зашитой «90» (rev/consensus.md F28).
func TestTVProfileBudgetHint(t *testing.T) {
	cfg := config.Default()
	s := &Server{d: &Deps{Cfg: cfg, TV: config.TVProfile{MaxLinkMbps: 100}}, startedAt: time.Now()}
	rec := httptest.NewRecorder()
	s.handleTVProfile(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tv-profile", nil))
	if !strings.Contains(rec.Body.String(), "100 ×") {
		t.Errorf("budgetHint не использует maxLinkMbps=100: %s", rec.Body.String())
	}
}

// TestAuthMWHealthLanOnly — /health остаётся без токена, но СЕТЕВОЙ контур
// (auth.allowLanOnly) действует и на него: снаружи версия/uptime/TorrServer
// не видны (rev/4 P2.4, rev/consensus.md F12). Статика веб-морды — как раньше.
func TestAuthMWHealthLanOnly(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	newReq := func(path, remote string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = remote
		return req
	}

	cfg := config.Default()
	cfg.Auth.AllowLanOnly = true
	cfg.Auth.Token = "secret"
	s := &Server{d: &Deps{Cfg: cfg}}
	h := s.authMW(inner)

	// Health из LAN — проходит без токена.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("/api/v1/health", "192.168.1.5:50000"))
	if rec.Code != http.StatusOK {
		t.Errorf("health из LAN: HTTP %d, ожидалось 200", rec.Code)
	}
	// Health извне — отказ: allowLanOnly теперь действует и на health.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("/api/v1/health", "8.8.8.8:50000"))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("health извне: HTTP %d, ожидалось 401", rec.Code)
	}
	// Статика веб-морды по-прежнему доступна без токена и без LAN-проверки.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("/", "8.8.8.8:50000"))
	if rec.Code != http.StatusOK {
		t.Errorf("статика извне: HTTP %d, ожидалось 200", rec.Code)
	}
	// Обычное API без токена из LAN — 401 (поведение не изменилось).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("/api/v1/config", "192.168.1.5:50000"))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("config без токена: HTTP %d, ожидалось 401", rec.Code)
	}
	// Обычное API с верным токеном из LAN — проходит.
	rec = httptest.NewRecorder()
	req := newReq("/api/v1/config", "192.168.1.5:50000")
	req.Header.Set("Authorization", "Bearer secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("config с токеном: HTTP %d, ожидалось 200", rec.Code)
	}
	// allowLanOnly=false: health доступен и извне (решение администратора).
	cfg.Auth.AllowLanOnly = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("/api/v1/health", "8.8.8.8:50000"))
	if rec.Code != http.StatusOK {
		t.Errorf("health извне при allowLanOnly=false: HTTP %d, ожидалось 200", rec.Code)
	}
}
