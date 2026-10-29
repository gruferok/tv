package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Некорректный session в пути → 400, а не обращение к HLS/Registry (ревью 8, S1).
func TestPlaySessionPathRejectsTraversal(t *testing.T) {
	s := &Server{d: &Deps{}}
	handlers := map[string]http.HandlerFunc{
		"stop":      s.handlePlayStop,
		"heartbeat": s.handleHeartbeat,
		"error":     s.handlePlayError,
	}
	for name, h := range handlers {
		for _, bad := range []string{"../..", "..", "a/b", `a\b`} {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/play/x/"+name, strings.NewReader("{}"))
			r.SetPathValue("session", bad)
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s(%q): статус %d, want 400", name, bad, w.Code)
			}
		}
	}
}
