package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/fsmedia"
)

func TestConfigPutDoesNotPublishWhenSaveFails(t *testing.T) {
	oldRoot := t.TempDir()
	newRoot := t.TempDir()
	cfg := config.Default()
	cfg.Files.Roots = []string{oldRoot}
	// Путь намеренно является существующим каталогом: временный файл создастся,
	// но атомарная замена каталога завершится ошибкой.
	cfg.Path = t.TempDir()
	files := fsmedia.New(cfg.Files, nil, nil)
	s := New(&Deps{Cfg: cfg, Files: files})
	body := `{"files":{"roots":["` + filepath.ToSlash(newRoot) + `"]}}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleConfigPut(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	if len(cfg.Files.Roots) != 1 || cfg.Files.Roots[0] != oldRoot {
		t.Fatalf("failed save changed in-memory config roots: %#v", cfg.Files.Roots)
	}
	roots := files.Roots()
	if len(roots) != 1 || roots[0] != oldRoot {
		t.Fatalf("failed save changed live fsmedia roots: %#v", roots)
	}
}
