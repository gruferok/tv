package api

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ErrBadArtName — имя файла постера недопустимо (попытка выйти за каталог постеров).
var ErrBadArtName = errors.New("некорректное имя файла постера")

// handleArt — GET /api/v1/art/{name}: раздача постеров/фонов из data/posters.
//
// Постеры — статика внутри каталога кэша каталога (config.catalog.cacheDir), поэтому
// имя жёстко проверяется: ни `..`, ни слэшей, только имя файла.
func (s *Server) handleArt(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := validateArtName(name); err != nil {
		s.writeError(w, r, errBadRequest("%v", err))
		return
	}
	cfg := s.d.Cfg.Snapshot()
	if cfg == nil {
		s.writeError(w, r, errNotFound("постер "+name))
		return
	}
	dir := cfg.Resolve(cfg.Catalog.CacheDir)
	path := filepath.Join(dir, name)
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		s.writeError(w, r, errNotFound("постер "+name))
		return
	}
	f, err := os.Open(path)
	if err != nil {
		s.writeError(w, r, errInternal(err))
		return
	}
	defer func() { _ = f.Close() }()
	// Content-Type по расширению: постеры бывают png/webp, а не только jpeg
	// (ревью 10, п.3.2). mime.TypeByExtension для webp в старых Go может быть
	// пустым — тогда честный фолбэк на jpeg.
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if ct == "" {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	// Постеры неизменяемы: имя содержит идентификатор, содержимое меняется только с новой записью каталога.
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// validateArtName: только «имя.расширение» из безопасного набора символов.
func validateArtName(name string) error {
	if name == "" {
		return errors.New("пустое имя")
	}
	if strings.ContainsAny(name, `/:\\`) || strings.Contains(name, "..") {
		return errors.New("имя не должно содержать разделителей пути")
	}
	if filepath.Base(name) != name {
		return errors.New("ожидается только имя файла")
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return nil
	default:
		return errors.New("поддерживаются только jpg/png/webp")
	}
}
