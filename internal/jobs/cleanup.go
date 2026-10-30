package jobs

import (
	"os"
	"path/filepath"
	"time"
)

// CleanupStale удаляет из каталога dir записи верхнего уровня (файлы и каталоги
// целиком), которые не менялись дольше olderThan. Это уборка кэша, который
// растёт сам: постеры каталога (data/posters) и сессионные каталоги HLS
// (data/cache/hls — сюда же попадают осиротевшие после падения orc).
//
// Контракт безопасности:
//   - olderThan <= 0 — выключено (ничего не удаляем);
//   - отсутствующий каталог — не ошибка (нечего чистить);
//   - mtime записи — время её последнего изменения, поэтому занятые сессии
//     и свежие постеры под удаление не попадают.
//
// Поле jobs.cacheCleanupDays из конфига (rev/consensus.md F25).
func CleanupStale(dir string, olderThan time.Duration) (int, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := time.Now().Add(-olderThan)
	removed := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		// Один неудалившийся файл не должен блокировать остальную уборку.
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			continue
		}
		removed++
	}
	return removed, nil
}
