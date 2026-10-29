package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

// /api/v1/health без токена, но под allowLanOnly: внешний адрес не должен
// получать ответ (ревью 8, S3; подтверждено агентом 4).
func TestHealthRespectsAllowLanOnly(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.AllowLanOnly = true
	cfg.Auth.Token = "secret"
	s := &Server{d: &Deps{Cfg: cfg}}
	h := s.authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name, remote string
		want         int
	}{
		{"публичный адрес", "8.8.8.8:5000", http.StatusUnauthorized},
		{"LAN", "192.168.1.20:5000", http.StatusOK},
		{"loopback", "127.0.0.1:5000", http.StatusOK},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		r.RemoteAddr = c.remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: статус %d, want %d", c.name, w.Code, c.want)
		}
	}
}
