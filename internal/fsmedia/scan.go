package fsmedia

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"orc/internal/store"
)

// ErrNoRoots — сканировать нечего: не заданы папки (config.files.roots).
//
// Без этой ошибки скан «успешно» находил ноль файлов, и на ТВ это выглядело как
// «Главная пустая, файлов нет» без единой подсказки, что делать.
var ErrNoRoots = errors.New("не заданы папки для сканирования (config.files.roots)")

// ScanResult — итог сканирования корней.
type ScanResult struct {
	Files     int      `json:"files"`              // найдено медиа-файлов
	Dirs      int      `json:"dirs"`               // просмотрено каталогов
	Skipped   int      `json:"skipped"`            // файлов с неподдерживаемым расширением
	Unchanged int      `json:"unchanged"`          // уже в каталоге и не менялись (incremental)
	Missing   int      `json:"missing"`            // помечено отсутствующими на диске (MarkMissing)
	Items     int      `json:"items"`              // записей каталога записано/обновлено
	Sources   int      `json:"sources"`            // источников записано/обновлено
	Roots     []string `json:"roots"`              // какие корни обошли
	Warnings  []string `json:"warnings,omitempty"` // что пропущено и почему
	DryRun    bool     `json:"dryRun,omitempty"`   // без записи в БД (s.st == nil)
}

// Progress — обратный вызов о ходе сканирования (для задач jobs.Manager).
type Progress func(done, total int, path string)

// batchSize — сколько записей пишем одной транзакцией. Компромисс между числом
// fsync (мелкие пачки) и памятью на очень больших библиотеках (крупные пачки).
const batchSize = 200

// Scan обходит папки рекурсивно и заносит медиа-файлы в каталог
// (media_source + media_item). Без этого шага у файла нет идентификатора,
// /play его не находит, а «Продолжить» и «История» остаются пустыми.
//
// Свойства:
//   - идемпотентность: id источника и записи выводятся из пути, поэтому повторный
//     скан обновляет те же строки, а не плодит дубликаты;
//   - безопасность: обходятся только разрешённые корни (s.Allowed), скрытые
//     каталоги (на «.» и «$») и исключения (config.files.excludeGlobs) пропускаются;
//   - st == nil — «сухой» прогон: считаем файлы, ничего не пишем (тесты и режим
//     диагностики, когда БД не поднялась);
//   - mode: "incremental" (по умолчанию) пропускает файлы, у которых в каталоге
//     уже есть источник с теми же size и mtime; "full" перезаписывает всё.
//
// После успешного прохода по корню помечает отсутствующие файлы (MarkMissing):
// пропавший фильм пропадает из «Главной», но остаётся в истории. Файлы вне
// успешно обойдённых корней и всё, что видел скан, не трогаются.
func (s *Server) Scan(ctx context.Context, roots []string, mode string, progress Progress) (ScanResult, error) {
	if mode == "" {
		mode = "incremental"
	}
	if len(roots) == 0 {
		roots = s.Roots()
	}
	if len(roots) == 0 {
		return ScanResult{}, ErrNoRoots
	}

	res := ScanResult{Roots: make([]string, 0, len(roots)), DryRun: s.st == nil}
	// seen — все медиафайлы, которые скан реально видел (включая unchanged).
	// okRoots — корни, обход которых завершился без ошибки: только по ним можно
	// утверждать, что отсутствующий в seen файл действительно исчез.
	seen := make(map[string]bool, 1024)
	var okRoots []string
	var items []store.MediaItem
	var sources []store.MediaSource
	var fatal error // ошибка записи в БД: обход прекращаем, а не «успешно» теряем пачку

	flush := func() error {
		if len(sources) == 0 {
			return nil
		}
		if s.st != nil {
			if err := s.st.Media.UpsertBatch(ctx, items, sources); err != nil {
				return err
			}
		}
		res.Items += len(items)
		res.Sources += len(sources)
		items = items[:0]
		sources = sources[:0]
		return nil
	}

	for i, root := range roots {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		// Корень приводим к абсолютному пути: и Allowed, и WalkDir, и id источника
		// должны видеть один и тот же путь независимо от рабочего каталога orc.
		clean, aerr := filepath.Abs(root)
		if aerr != nil {
			res.Warnings = append(res.Warnings, "некорректный путь, пропущен: "+root)
			continue
		}
		clean = filepath.Clean(clean)
		if !s.Allowed(clean) {
			res.Warnings = append(res.Warnings,
				"корень вне разрешённых, пропущен: "+clean)
			continue
		}
		res.Roots = append(res.Roots, clean)
		if progress != nil {
			progress(i, len(roots), "Сканирую "+clean)
		}
		walkErr := filepath.WalkDir(clean, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				// Один недоступный каталог не должен срывать весь скан:
				// на Windows это обычное дело (нет прав, отключённый диск).
				res.Warnings = append(res.Warnings, "пропущено: "+path+" ("+err.Error()+")")
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := d.Name()
			if d.IsDir() {
				if path != clean && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$")) {
					return fs.SkipDir
				}
				if s.excluded(path) {
					return fs.SkipDir
				}
				res.Dirs++
				return nil
			}
			if s.excluded(path) || !s.IsMediaFile(path) {
				res.Skipped++
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				res.Warnings = append(res.Warnings, "нет данных о файле: "+path+" ("+ierr.Error()+")")
				return nil
			}
			res.Files++
			seen[path] = true
			if mode != "full" && s.st != nil {
				// Уже в каталоге и файл не менялся — не трогаем строки: повторный
				// скан большой библиотеки иначе пишет тысячи одинаковых UPDATE.
				// missing=1 (файл когда-то пропадал) — перезаписываем: иначе запись
				// навсегда осталась бы скрытой в «полке» и на «Главной».
				if prev, perr := s.st.Media.SourceByPath(ctx, path); perr == nil && !prev.Missing &&
					prev.Size == info.Size() && prev.MTime.Equal(info.ModTime().UTC()) {
					res.Unchanged++
					return nil
				}
			}
			title, year := ParseName(name)
			itemID := ItemIDFor(path)
			items = append(items, store.MediaItem{
				ID: itemID, Kind: "movie", Title: title, Year: year,
			})
			sources = append(sources, store.MediaSource{
				ID: SourceIDFor(path), MediaItemID: itemID, Type: "file",
				Path: path, Size: info.Size(), MTime: info.ModTime().UTC(),
				Container: strings.ToLower(filepath.Ext(path)),
			})
			if len(sources) >= batchSize {
				if ferr := flush(); ferr != nil {
					fatal = ferr
					return ferr
				}
			}
			return nil
		})
		if fatal != nil {
			return res, fatal
		}
		if walkErr != nil && !errors.Is(walkErr, context.Canceled) && !errors.Is(walkErr, context.DeadlineExceeded) {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.Warnings = append(res.Warnings, "обход "+clean+": "+walkErr.Error())
		} else if walkErr == nil {
			okRoots = append(okRoots, clean)
		}
		if err := flush(); err != nil {
			return res, err
		}
		if progress != nil {
			progress(i+1, len(roots), "Готово: "+clean)
		}
	}
	if err := flush(); err != nil {
		return res, err
	}
	if s.st != nil && len(okRoots) > 0 {
		if err := s.markMissing(ctx, okRoots, seen, &res); err != nil {
			return res, err
		}
	}
	if s.lg != nil && len(res.Warnings) > 0 {
		s.lg.Warn("скан каталога завершён с предупреждениями",
			"files", res.Files, "warnings", len(res.Warnings))
	}
	return res, nil
}

// SourceIDFor — стабильный идентификатор источника по пути.
//
// Детерминированность важна: скан запускают повторно (после добавления фильмов),
// и случайный id каждый раз создавал бы в каталоге новую запись на тот же файл.
// Регистр приводится к нижнему — на Windows «D:\Movies» и «d:\movies» один файл.
func SourceIDFor(path string) string { return hashID("f", path) }

// ItemIDFor — стабильный идентификатор записи каталога для файла.
// Sprint 4 заменит его на сопоставление с TMDB, но id останется тем же —
// иначе история просмотров потеряет связь с уже просмотренным.
func ItemIDFor(path string) string { return hashID("m", filepath.Clean(path)+"|file") }

// HashID — детерминированный идентификатор для произвольного ключа.
// Нужен вне «полки»: у файла внутри раздачи ключ — «torrent|<hash>|<fileIndex>»,
// и он обязан быть стабильным, иначе каждая сессия создаёт новую запись каталога.
func HashID(prefix, key string) string { return hashID(prefix, key) }

func hashID(prefix, key string) string {
	// Разделители и регистр нормализуются независимо от платформы: на Windows
	// «D:\\Movies\\X.mkv» и «d:/movies/x.mkv» — один файл, и id не должен от них
	// зависеть (ревью 2026-10-29, C35). filepath.ToSlash на Linux обратный слэш
	// не трогает, поэтому заменяем его явно.
	key = strings.ReplaceAll(key, "\\", "/")
	key = path.Clean(key)
	sum := sha256.Sum256([]byte(strings.ToLower(key)))
	return prefix + "_" + hex.EncodeToString(sum[:])[:12]
}

var (
	reYear     = regexp.MustCompile(`(?:^|[\s._(\[-])((?:19|20)\d{2})(?:[\s._)\]-]|$)`)
	reSpaces   = regexp.MustCompile(`\s+`)
	reTailJunk = regexp.MustCompile(`[\s._-]+$`)
)

// ParseName превращает имя файла в человеческое название и год.
//
// «Дюна.2021.2160p.WEB-DL.mkv» → («Дюна», 2021). Правило простое и предсказуемое:
// год — первое отдельное число 1900..2099, название — всё до него. Полноценное
// распознавание сезонов/эпизодов — задача каталога (Sprint 4, docs/06 §5).
func ParseName(name string) (string, int) {
	// Имя может быть как базовым, так и полным путём (в том числе Windows-путём
	// с обратными слэшами на Linux): берём последний элемент по обоим
	// разделителям, иначе в название попадал весь каталог (ревью 2026-10-29, C35).
	base := name
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if base == "" {
		return name, 0
	}
	human := strings.NewReplacer(".", " ", "_", " ").Replace(base)
	human = reSpaces.ReplaceAllString(human, " ")
	human = strings.TrimSpace(human)

	year := 0
	if loc := reYear.FindStringSubmatchIndex(human); loc != nil {
		// Год считаем только если перед ним есть название: «1917» и «2012» —
		// это фильмы, а не годы выпуска, и превращать их в пустое имя нельзя.
		head := reTailJunk.ReplaceAllString(strings.TrimSpace(human[:loc[0]]), "")
		if head != "" {
			if y, err := strconv.Atoi(human[loc[2]:loc[3]]); err == nil {
				year = y
				human = head
			}
		}
	}
	human = reTailJunk.ReplaceAllString(human, "")
	human = strings.TrimSpace(human)
	if human == "" {
		return base, year
	}
	return human, year
}

// markMissing помечает файловые источники, которых больше нет на диске, но
// только внутри успешно обойдённых корней и только те, что скан не видел
// (исключённые глобами файлы существуют и остаются в каталоге).
func (s *Server) markMissing(ctx context.Context, roots []string, seen map[string]bool, res *ScanResult) error {
	all, err := s.st.Media.FileSources(ctx)
	if err != nil {
		return err
	}
	var missing []string
	for _, src := range all {
		if seen[src.Path] {
			continue
		}
		if !underAnyRoot(src.Path, roots) {
			continue
		}
		if _, statErr := os.Stat(src.Path); statErr == nil || !os.IsNotExist(statErr) {
			// Файл на месте (например, отфильтрован исключением) или ошибка доступа:
			// «отсутствующим» не помечаем.
			continue
		}
		missing = append(missing, src.ID)
	}
	if len(missing) == 0 {
		return nil
	}
	if err := s.st.Media.MarkMissing(ctx, missing); err != nil {
		return err
	}
	res.Missing = len(missing)
	return nil
}

// underAnyRoot — путь лежит внутри одного из корней (с учётом разделителя).
func underAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		if path == root {
			return true
		}
		prefix := root
		if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
			prefix += string(os.PathSeparator)
		}
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
