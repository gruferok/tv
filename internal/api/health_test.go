package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/torrent"
)

type healthEngine struct {
	torrent.Engine
	err error
}

func (e *healthEngine) Health(context.Context) error { return e.err }

func healthServer(t *testing.T, err error) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Auth.Disabled = true
	return New(&Deps{Cfg: cfg, Torrent: &healthEngine{err: err}})
}

func getHealth(srv *Server, remote string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	if remote != "" {
		req.RemoteAddr = remote
	}
	rec := httptest.NewRecorder()
	// Через полную цепочку мидлварей: авторизация и allowLanOnly живут там,
	// а не в mux.
	srv.handler.ServeHTTP(rec, req)
	return rec
}

// Остановленный TorrServer — это «down» и 503, а не «degraded» с 200: клиент
// показывал зелёный светофор при неработающем моторе (ревью 2026-10-29, C16).
func TestHealthDownWhenTorrServerStopped(t *testing.T) {
	srv := healthServer(t, fmt.Errorf("%w: dial tcp 127.0.0.1:8090: connect: connection refused", torrent.ErrNotRunning))
	rec := getHealth(srv, "192.168.1.10:5000")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d, ожидался 503 (тело: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"torrserver":"down"`) {
		t.Fatalf("ожидался torrserver=down: %s", rec.Body.String())
	}
}

// Прочие ошибки мотора (таймаут, 500) — «degraded» с 200: orc работает.
func TestHealthDegradedOnOtherError(t *testing.T) {
	srv := healthServer(t, errors.New("timeout"))
	rec := getHealth(srv, "192.168.1.10:5000")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"torrserver":"degraded"`) {
		t.Fatalf("ожидался torrserver=degraded: %s", rec.Body.String())
	}
}

// allowLanOnly распространяется и на /health: снаружи — 401, без обращения к мотору.
func TestHealthRejectsExternalAddressWithLanOnly(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = true
	srv := New(&Deps{Cfg: cfg, Torrent: &healthEngine{}})
	rec := getHealth(srv, "203.0.113.9:5000")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("внешний адрес: код %d, ожидался 401 (тело: %s)", rec.Code, rec.Body.String())
	}
	// Своя LAN — по-прежнему 200 без токена.
	rec = getHealth(srv, "192.168.1.10:5000")
	if rec.Code != http.StatusOK {
		t.Fatalf("LAN: код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
}
