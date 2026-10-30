package fsmedia

import (
	"path/filepath"
	"sync"
	"testing"

	"orc/internal/config"
)

// TestSetRootsConcurrentWithScan — корни «полки» меняются на ходу (правка
// конфига из веб-морды), пока идёт обход диска.
//
// Регрессия (ревью 6/9/10, rev/2.md X-11): настройки читались и писались без
// блокировки — гонка данных. Проверяется детектором гонок (go test -race).
func TestSetRootsConcurrentWithScan(t *testing.T) {
	root := t.TempDir()
	fs := New(config.Files{Roots: []string{root}}, nil, nil)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			fs.SetRoots([]string{root}, []string{"*.tmp"}, []string{".mkv", ".mp4"})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = fs.Roots()
			_ = fs.IsMediaFile(filepath.Join(root, "Дюна.2021.mkv"))
			_ = fs.Allowed(filepath.Join(root, "Дюна.2021.mkv"))
			_ = fs.excluded(filepath.Join(root, "sample.mkv"))
		}
	}()
	wg.Wait()
	if len(fs.Roots()) != 1 {
		t.Fatalf("после правок корней ожидался 1, получено %d", len(fs.Roots()))
	}
}
