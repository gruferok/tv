package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/jobs"
)

func TestHealthReportsServicesDegradationWatchdogAndRuntimeSoak(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	cfg.FFmpeg.Path = "nonexistent-dir/no-such-ffmpeg-binary"

	wd := jobs.NewWatchdog(nil, 10*time.Second, time.Second, 20*time.Second)
	flakyOK := false
	wd.Register(jobs.WatchTarget{
		Name: "browser",
		Check: func(context.Context) error {
			if flakyOK {
				return nil
			}
			return errors.New("тестовое падение Chrome")
		},
		Restart: func(context.Context) error {
			flakyOK = true
			return nil
		},
	})
	wd.Step(context.Background(), time.Date(2026, 11, 12, 15, 0, 0, 0, time.UTC))

	srv := New(&Deps{
		Cfg:      cfg,
		Torrent:  &healthEngine{err: errors.New("таймаут мотора")},
		Watchdog: wd,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d: %s", rec.Code, rec.Body.String())
	}

	var h HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
		t.Fatalf("разбор HealthResponse: %v", err)
	}
	if h.ORC != "degraded" {
		t.Fatalf("ожидался orc=degraded при деградировавшем моторе, получено %q", h.ORC)
	}
	for _, key := range []string{"browser", "ffmpeg", "torrserver", "dns", "core"} {
		if _, ok := h.Services[key]; !ok {
			t.Fatalf("в services отсутствует служба %q: %+v", key, h.Services)
		}
	}
	if h.Services["torrserver"].State != "degraded" || h.Services["torrserver"].Reason == "" {
		t.Fatalf("torrserver должен нести degraded + причину: %+v", h.Services["torrserver"])
	}
	if h.Services["browser"].Restarts != 1 {
		t.Fatalf("ожидался счётчик перезапуска watchdog Restarts=1 у browser: %+v", h.Services["browser"])
	}
	if h.Memory == nil || h.Memory.Soak30m != "runtime" {
		t.Fatalf("оценка памяти за 30 мин должна быть помечена runtime: %+v", h.Memory)
	}
}
