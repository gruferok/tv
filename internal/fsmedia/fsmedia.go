// Package fsmedia — «полка файлов» и Range-раздача (docs/06 §2, docs/05 §3.2).
//
// Безопасность: orc отдаёт файлы ТОЛЬКО внутри разрешённых корней (config.files.roots).
// Любая попытка выйти за корень (в том числе через .. или симлинк) — ошибка ErrOutsideRoots,
// API превращает её в 400 BAD_REQUEST.
package fsmedia

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"orc/internal/config"
	"orc/internal/log"
	"orc/internal/store"
)

// ErrOutsideRoots — путь вне разрешённых корней.
var ErrOutsideRoots = errors.New("путь вне разрешённых корней")

// ErrNotAFile — путь существует, но это не файл.
var ErrNotAFile = errors.New("не файл")

// Server — листинг «полки» и раздача файлов.
type Server struct {
	/* mu защищает cfg: корни меняет PUT /api/v1/config (SetRoots), а читают их
	   обработчики листинга и раздачи файлов в других горутинах. Без блокировки
	   это гонка на срезе — -race падает на первом же «сохранить папки» во время
	   листинга (находки 6 агентов). */
	mu  sync.RWMutex
	cfg config.Files
	st  *store.Store
	lg  *log.Logger
}

// configSnapshot отдаёт копию структуры настроек: срезы в ней не мутируются
// (SetRoots подменяет их целиком), поэтому копии достаточно под RLock.
func (s *Server) configSnapshot() config.Files {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// New создаёт сервер раздачи файлов.
func New(cfg config.Files, st *store.Store, lg *log.Logger) *Server {
	roots := make([]string, 0, len(cfg.Roots))
	for _, r := range cfg.Roots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		roots = append(roots, filepath.Clean(abs))
	}
	cfg.Roots = roots
	if len(cfg.Extensions) == 0 {
		cfg.Extensions = []string{".mkv", ".mp4", ".avi", ".ts", ".m4v", ".mov"}
	}
	return &Server{cfg: cfg, st: st, lg: lg}
}

// SetRoots меняет разрешённые корни «на лету» (правка конфига из веб-морды).
// Используется обработчиком PUT /api/v1/config, чтобы не перезапускать orc.
func (s *Server) SetRoots(roots []string, excludeGlobs, extensions []string) {
	clean := make([]string, 0, len(roots))
	for _, r := range roots {
		if abs, err := filepath.Abs(r); err == nil {
			clean = append(clean, filepath.Clean(abs))
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Roots = clean
	if excludeGlobs != nil {
		s.cfg.ExcludeGlobs = append([]string(nil), excludeGlobs...)
	}
	if len(extensions) > 0 {
		s.cfg.Extensions = append([]string(nil), extensions...)
	}
}

// Roots отдаёт разрешённые корни (для веб-морды и диагностики).
func (s *Server) Roots() []string { return append([]string(nil), s.configSnapshot().Roots...) }

// Allowed проверяет, что путь находится внутри разрешённого корня.
//
// Проверка двухступенчатая: сначала лексическая (Clean + префикс с разделителем —
// защита от «D:\MoviesOther» при корне «D:\Movies»), затем физическая: симлинки и
// junction'ы раскрываются. Без второй ступени ссылка внутри разрешённой папки
// уводила бы за её пределы (junction в Windows умеет создать любой пользователь,
// и при обычном чтении он неотличим от каталога) — пакет обещает эту защиту.
func (s *Server) Allowed(path string) bool {
	if path == "" {
		return false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	clean := filepath.Clean(abs)
	if !s.withinRoots(clean) {
		return false
	}
	real := resolvePath(clean)
	if real == clean {
		return true
	}
	return s.withinRoots(real)
}

// withinRoots — лексическая проверка «путь внутри одного из корней».
// Корень тоже проверяется в раскрытом виде: разрешённая папка сама может быть
// junction'ом (D:\Movies → E:\Films), и путь из листинга придёт уже физическим.
func (s *Server) withinRoots(clean string) bool {
	for _, root := range s.configSnapshot().Roots {
		if sameOrInside(clean, root) {
			return true
		}
		if real := resolvePath(root); real != root && sameOrInside(clean, real) {
			return true
		}
	}
	return false
}

// sameOrInside — путь равен корню или лежит внутри него. На Windows сравнение
// регистронезависимое: файловая система там не различает «D:\Movies» и «d:\movies».
func sameOrInside(clean, root string) bool {
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
		root = strings.ToLower(root)
	}
	return clean == root || strings.HasPrefix(clean, root+string(os.PathSeparator))
}

// resolvePath раскрывает симлинки и junction'ы. Если путь (или его хвост) ещё не
// существует, раскрывается ближайший существующий предок, а остаток приклеивается
// обратно — так проверка работает и для путей, которые только предстоит создать.
func resolvePath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		if abs, absErr := filepath.Abs(real); absErr == nil {
			return filepath.Clean(abs)
		}
	}
	dir := path
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		if real, err := filepath.EvalSymlinks(parent); err == nil {
			rel, relErr := filepath.Rel(parent, path)
			if relErr != nil {
				return path
			}
			if abs, absErr := filepath.Abs(filepath.Join(real, rel)); absErr == nil {
				return filepath.Clean(abs)
			}
			return path
		}
		dir = parent
	}
}

// IsMediaFile сообщает, относится ли расширение к поддерживаемым.
func (s *Server) IsMediaFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	for _, e := range s.configSnapshot().Extensions {
		if strings.ToLower(e) == ext {
			return true
		}
	}
	return false
}

// Entry — элемент листинга (ответ GET /api/v1/files).
type Entry struct {
	Type  string `json:"type"` // dir | file
	Name  string `json:"name"`
	Path  string `json:"path"`
	ID    string `json:"id,omitempty"` // f_xxxx — только для файлов, которые есть в каталоге
	Size  int64  `json:"size,omitempty"`
	MTime string `json:"mtime,omitempty"`
	Media bool   `json:"media"` // поддерживаем ли проигрывать (расширение)
}

// List возвращает содержимое каталога (только внутри разрешённых корней).
// sortBy: name | date | size.
func (s *Server) List(path, sortBy string) ([]Entry, error) {
	if path == "" {
		// Пустой путь — показываем корни как «папки верхнего уровня».
		cfg := s.configSnapshot()
		out := make([]Entry, 0, len(cfg.Roots))
		for _, r := range cfg.Roots {
			out = append(out, Entry{Type: "dir", Name: r, Path: r})
		}
		return out, nil
	}
	if !s.Allowed(path) {
		return nil, ErrOutsideRoots
	}
	dir, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("каталог недоступен: %w", err)
	}
	entries := make([]Entry, 0, len(dir))
	for _, d := range dir {
		name := d.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") {
			continue // служебные и скрытые
		}
		full := filepath.Join(path, name)
		if s.excluded(full) {
			continue
		}
		info, err := d.Info()
		if err != nil {
			continue
		}
		e := Entry{Name: name, Path: full, MTime: info.ModTime().UTC().Format(time.RFC3339)}
		if d.IsDir() {
			e.Type = "dir"
		} else {
			e.Type = "file"
			e.Size = info.Size()
			e.Media = s.IsMediaFile(full)
			if !e.Media {
				continue // в «полке» показываем только медиа-файлы
			}
			if s.st != nil {
				if src, serr := s.st.Media.SourceByPath(ctxTODO(), full); serr == nil {
					e.ID = src.ID
				}
			}
		}
		entries = append(entries, e)
	}
	sortEntries(entries, sortBy)
	return entries, nil
}

func (s *Server) excluded(p string) bool {
	for _, g := range s.configSnapshot().ExcludeGlobs {
		if globMatch(g, p) {
			return true
		}
	}
	return false
}

// globMatch — сопоставление пути с шаблоном files.excludeGlobs.
//
// Раньше здесь была подстрока (strings.Contains): «**/sample/**» исключал
// «Sample Movie» и даже «Resample», а шаблон с путём Windows
// («D:\Movies\Private\*») не работал вообще — обратный слэш оставался в пути,
// и приватная папка попадала в «полку» (находки 6, 7, 9). Теперь шаблон и путь
// нормализуются (разделитель «/», нижний регистр) и сравниваются по сегментам:
// поддерживаются «*», «?», «**» и шаблон-хвост пути.
func globMatch(pattern, p string) bool {
	pat := normGlob(pattern)
	if pat == "" {
		return false
	}
	segments := strings.Split(normGlob(p), "/")
	if !strings.Contains(pat, "/") {
		// Шаблон без «/» — про имя: файла или любого каталога в пути.
		for _, seg := range segments {
			if ok, err := path.Match(pat, seg); err == nil && ok {
				return true
			}
		}
		return false
	}
	// Шаблон с «/» описывает хвост пути: «Movies/Private/**», «D:/Movies/Private/*».
	patternParts := strings.Split(pat, "/")
	for i := range segments {
		if matchSegments(patternParts, segments[i:]) {
			return true
		}
	}
	return matchSegments(patternParts, segments)
}

// normGlob приводит шаблон или путь к виду «a/b/c» в нижнем регистре.
func normGlob(s string) string {
	s = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s, "\\", "/")))
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	s = strings.TrimSuffix(s, "/")
	return s
}

// matchSegments сравнивает шаблон и путь по сегментам; «**» — любое число сегментов.
func matchSegments(pattern, segments []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			if len(pattern) == 1 {
				return true
			}
			for i := 0; i <= len(segments); i++ {
				if matchSegments(pattern[1:], segments[i:]) {
					return true
				}
			}
			return false
		}
		if len(segments) == 0 {
			return false
		}
		ok, err := path.Match(pattern[0], segments[0])
		if err != nil || !ok {
			return false
		}
		pattern, segments = pattern[1:], segments[1:]
	}
	return len(segments) == 0
}

func sortEntries(entries []Entry, sortBy string) {
	// Каталоги всегда выше файлов — так удобнее навигация с пульта.
	less := func(i, j int) bool { return entries[i].Name < entries[j].Name }
	switch sortBy {
	case "date":
		less = func(i, j int) bool { return entries[i].MTime > entries[j].MTime }
	case "size":
		less = func(i, j int) bool { return entries[i].Size > entries[j].Size }
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if (entries[i].Type == "dir") != (entries[j].Type == "dir") {
			return entries[i].Type == "dir"
		}
		return less(i, j)
	})
}

// ServeBySourceID отдаёт файл источника по id (GET /api/v1/file/{id}) с поддержкой Range.
// Именно этот эндпоинт использует ТВ в режиме direct (docs/05 §3.2).
func (s *Server) ServeBySourceID(w http.ResponseWriter, r *http.Request, sourceID string) error {
	if s.st == nil {
		return errors.New("каталог недоступен (БД не инициализирована)")
	}
	src, err := s.st.Media.Source(ctxOf(r), sourceID)
	if err != nil {
		return err
	}
	if src.Type != "file" {
		return fmt.Errorf("источник %s — не файл на диске (type=%s)", sourceID, src.Type)
	}
	if src.Missing {
		return fmt.Errorf("файл %s больше не найден на диске", src.Path)
	}
	return s.ServePath(w, r, src.Path)
}

// ServePath отдаёт файл по абсолютному пути (путь обязан быть внутри корней).
func (s *Server) ServePath(w http.ResponseWriter, r *http.Request, path string) error {
	if !s.Allowed(path) {
		return ErrOutsideRoots
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return ErrNotAFile
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	// http.ServeContent сам разбирает Range/If-Range/If-Modified-Since —
	// это ровно то поведение, которое нужно AVPlay в режиме direct.
	w.Header().Set("Content-Type", contentType(path))
	w.Header().Set("Accept-Ranges", "bytes")
	// Кэш: файл на диске не меняется, но пометка «private» не даёт кэшировать его посредникам.
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, filepath.Base(path), st.ModTime(), f)
	return nil
}

// contentType подбирает MIME по контейнеру: AVPlay ориентируется и на него тоже.
func contentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv":
		return "video/x-matroska"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".ts":
		return "video/mp2t"
	case ".avi":
		return "video/x-msvideo"
	case ".mov":
		return "video/quicktime"
	case ".srt":
		return "application/x-subrip"
	case ".vtt":
		return "text/vtt; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}
