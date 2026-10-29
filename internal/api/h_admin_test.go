package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
)

// TestHandleRotateTokenSuccess — ротация: новый токен в ответе, в памяти и на диске.
func TestHandleRotateTokenSuccess(t *testing.T) {
	cfg := config.Default()
	cfg.Begin()
	stale, err := cfg.EnsureTokenLocked() // Path=="": генерация без записи
	cfg.End()
	if err != nil || stale == "" {
		t.Fatalf("стартовый токен не создан: %q, %v", stale, err)
	}
	cfg.Path = filepath.Join(t.TempDir(), "orc.config.json")

	s := &Server{d: &Deps{Cfg: cfg}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	s.handleRotateToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("код ответа %d, ожидался 200; тело: %s", rec.Code, rec.Body.String())
	}
	got := cfg.Token()
	if got == "" || got == stale {
		t.Fatalf("токен не перегенерирован: %q -> %q", stale, got)
	}
	if !strings.Contains(rec.Body.String(), got) {
		t.Fatalf("в ответе нет нового токена: %s", rec.Body.String())
	}
	b, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatalf("конфиг не записан: %v", err)
	}
	if !strings.Contains(string(b), got) {
		t.Fatalf("на диске остался старый токен: %s", b)
	}
}

// TestHandleRotateTokenRollbackOnSaveError — при ошибке записи файла память
// откатывается к старому токену, ответ 500: в памяти и на диске не должно
// разъезжаться (R7-7).
func TestHandleRotateTokenRollbackOnSaveError(t *testing.T) {
	cfg := config.Default()
	cfg.Begin()
	stale, err := cfg.EnsureTokenLocked()
	cfg.End()
	if err != nil || stale == "" {
		t.Fatalf("стартовый токен не создан: %q, %v", stale, err)
	}
	// Каталога не существует — saveLocked упадёт на os.WriteFile.
	cfg.Path = filepath.Join(t.TempDir(), "no-such-dir", "orc.config.json")

	s := &Server{d: &Deps{Cfg: cfg}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	s.handleRotateToken(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код ответа %d, ожидался 500; тело: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Token(); got != stale {
		t.Fatalf("токен в памяти не откатился: %q, ожидался старый %q", got, stale)
	}
}
