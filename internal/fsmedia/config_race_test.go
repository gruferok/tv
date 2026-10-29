package fsmedia

import (
	"path/filepath"
	"sync"
	"testing"

	"orc/internal/config"
)

func TestSetRootsConcurrentReads(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	s := New(config.Files{
		Roots:      []string{rootA},
		Extensions: []string{".mp4"},
	}, nil, nil)
	fileA := filepath.Join(rootA, "a.mp4")
	fileB := filepath.Join(rootB, "b.mp4")

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if i == 0 {
					if j%2 == 0 {
						s.SetRoots([]string{rootA}, []string{"*.tmp"}, []string{".mp4"})
					} else {
						s.SetRoots([]string{rootB}, []string{"*.bak"}, []string{".mkv"})
					}
					continue
				}
				_ = s.Roots()
				_ = s.Allowed(fileA)
				_ = s.Allowed(fileB)
				_ = s.IsMediaFile(fileA)
				_ = s.excluded(fileA)
			}
		}(i)
	}
	wg.Wait()
}
