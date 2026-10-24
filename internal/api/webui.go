package api

import (
	"io"
	"net/http"
	"strings"

	"orc/web"
)

// serveWebAsset отдаёт статику веб-морды (вшита в бинарник).
// Условности: без кэша для html (после обновления orc морда должна обновиться),
// с коротким кэшем для js/css.
func (s *Server) serveWebAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	fsys := web.FS()
	f, err := fsys.Open(name)
	if err != nil {
		// Неизвестный путь — отдаём index.html (одностраничная морда).
		f, err = fsys.Open("index.html")
		if err != nil {
			http.Error(w, "веб-морда недоступна", http.StatusNotFound)
			return
		}
		name = "index.html"
	}
	defer func() { _ = f.Close() }()

	switch {
	case strings.HasSuffix(name, ".html"):
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
	case strings.HasSuffix(name, ".woff2"):
		// Шрифты морды лежат рядом (self-hosted). Без явного типа браузер
		// получит application/octet-stream и шрифт не применится.
		w.Header().Set("Content-Type", "font/woff2")
		w.Header().Set("Cache-Control", "public, max-age=300")
	case strings.HasSuffix(name, ".txt"):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, f); err != nil && s.d.Log != nil {
		s.d.Log.Warn("не удалось отдать статику веб-морды", "asset", name, "err", err.Error())
	}
}
