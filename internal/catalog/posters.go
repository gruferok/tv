package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxPosterBytes ограничивает размер скачиваемого постера (8 МБ достаточно для 1280px JPEG/WebP).
const MaxPosterBytes = 8 << 20

// PosterFetcher загружает байты постера у внешнего провайдера.
type PosterFetcher func(ctx context.Context, ref string) (data []byte, contentType string, err error)

// PosterCache хранит локальные копии постеров в config.catalog.cacheDir (data/posters),
// которые затем раздаются ТВ и веб-морде через GET /api/v1/art/{name}.
type PosterCache struct {
	dir string
}

// NewPosterCache создаёт кэш постеров в указанной директории.
func NewPosterCache(dir string) *PosterCache {
	return &PosterCache{dir: dir}
}

// Dir возвращает корневой каталог кэша постеров.
func (c *PosterCache) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// NameFor строит детерминированное безопасное имя файла для /api/v1/art/{name}
// (только p_<16 hex>.<jpg|png|webp> — без путей и спецсимволов).
func NameFor(ref string, ext string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ref)))
	cleanExt := normalizePosterExt(ext, ref)
	return "p_" + hex.EncodeToString(sum[:8]) + cleanExt
}

// Ensure проверяет наличие постера в кэше и при отсутствии скачивает его через fetch.
// Возвращает локальное имя файла (пригодное для /api/v1/art/{name}).
func (c *PosterCache) Ensure(ctx context.Context, ref string, fetch PosterFetcher) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return "", errors.New("каталог кэша постеров не настроен")
	}
	// Если уже передано локальное имя из кэша (например, p_1234abcd.jpg) и файл на месте — возвращаем как есть.
	if isLocalArtName(ref) {
		p := filepath.Join(c.dir, ref)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
			return ref, nil
		}
	}
	// Проверяем ранее закэшированный файл с любым из поддерживаемых расширений.
	for _, ext := range []string{".jpg", ".png", ".webp"} {
		cand := NameFor(ref, ext)
		if st, err := os.Stat(filepath.Join(c.dir, cand)); err == nil && !st.IsDir() && st.Size() > 0 {
			return cand, nil
		}
	}
	if fetch == nil {
		return "", errors.New("провайдер постеров недоступен")
	}

	data, ct, err := fetch(ctx, ref)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("пустой ответ постера")
	}
	if len(data) > MaxPosterBytes {
		return "", fmt.Errorf("постер превышает лимит (%d байт)", len(data))
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return "", err
	}
	name := NameFor(ref, extFromContentType(ct, ref))
	dst := filepath.Join(c.dir, name)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return name, nil
}

func isLocalArtName(s string) bool {
	if strings.ContainsAny(s, `/:\\`) || strings.Contains(s, "..") {
		return false
	}
	switch strings.ToLower(filepath.Ext(s)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return filepath.Base(s) == s
	default:
		return false
	}
}

func extFromContentType(ct, ref string) string {
	low := strings.ToLower(ct)
	switch {
	case strings.Contains(low, "png"):
		return ".png"
	case strings.Contains(low, "webp"):
		return ".webp"
	case strings.Contains(low, "jpeg"), strings.Contains(low, "jpg"):
		return ".jpg"
	default:
		return normalizePosterExt("", ref)
	}
}

func normalizePosterExt(ext, ref string) string {
	cand := strings.ToLower(strings.TrimSpace(ext))
	if cand == "" {
		u := ref
		if idx := strings.IndexByte(u, '?'); idx >= 0 {
			u = u[:idx]
		}
		cand = strings.ToLower(filepath.Ext(u))
	}
	switch cand {
	case ".png":
		return ".png"
	case ".webp":
		return ".webp"
	default:
		return ".jpg"
	}
}
