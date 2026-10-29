package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"orc/internal/config"
)

func rotateToken(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// TestRotateTokenPublishesNew — успешная ротация: новый токен в ответе, в памяти
// и в файле; старый перестаёт работать.
func TestRotateTokenPublishesNew(t *testing.T) {
	s, cfg := newConfigServer(t)
	cfg.SetToken("старый-токен-для-теста")
	old := cfg.Token()
	rec := rotateToken(t, s)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, тело: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("ответ: %v (%s)", err, rec.Body.String())
	}
	if len(body.Token) != 64 {
		t.Errorf("длина нового токена %d, ожидалось 64 hex-символа", len(body.Token))
	}
	if body.Token == old {
		t.Error("токен не изменился")
	}
	if got := cfg.Token(); got != body.Token {
		t.Errorf("в памяти %q, клиенту отдан %q", got, body.Token)
	}
	// Файл: после перезапуска orc должен подняться с тем же токеном.
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatalf("конфиг: %v", err)
	}
	var disk config.Config
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if disk.Auth.Token != body.Token {
		t.Errorf("на диске токен %q, ожидался новый %q", disk.Auth.Token, body.Token)
	}
}

// TestRotateTokenKeepsOldOnSaveError — если файл записать не удалось, старый токен
// обязан остаться рабочим: раньше в памяти оказывался новый токен, которого нет
// на диске, и ТВ получал 401 до перезапуска orc.
func TestRotateTokenKeepsOldOnSaveError(t *testing.T) {
	s, cfg := newConfigServer(t)
	old := cfg.Token()
	if err := os.MkdirAll(cfg.Path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	rec := rotateToken(t, s)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d, ожидалась 500; тело: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Token(); got != old {
		t.Fatalf("в памяти токен %q, ожидался прежний %q", got, old)
	}
	if body := rec.Body.String(); strings.Contains(body, "token") && !strings.Contains(body, "INTERNAL") {
		t.Errorf("в ответе об ошибке что-то похожее на токен: %s", body)
	}
	raw, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatalf("конфиг: %v", err)
	}
	var disk config.Config
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if disk.Auth.Token != old {
		t.Errorf("на диске токен %q, ожидался прежний", disk.Auth.Token)
	}
}
