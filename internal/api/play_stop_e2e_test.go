package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"orc/internal/config"
)

// Сквозной тест через настоящий ServeMux: закодированный обход пути не должен
// доходить до обработчика и давать 2xx (ревью 8, S1; соглашение, волна 1 DoD).
func TestPlayStopEncodedTraversalIs404(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = true // проверяем маршрутизацию и валидацию, а не токен
	srv := New(&Deps{Cfg: cfg})
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	for _, p := range []string{
		"/api/v1/play/%2e%2e%2f%2e%2e/stop",
		"/api/v1/play/..%2F..%2Fdata/stop",
	} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: статус %d, want 404", p, resp.StatusCode)
		}
	}
}
