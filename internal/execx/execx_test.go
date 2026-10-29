package execx

import (
	"context"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestStartReservesKeyAtomically(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test command uses /bin/sleep")
	}
	s := New(nil)
	cmd := Cmd{Name: "sleep", Key: "ffmpeg:session", Path: "/bin/sleep", Args: []string{"30"}}
	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	var started []*Process
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := s.Start(context.Background(), cmd)
			if err == nil {
				mu.Lock()
				started = append(started, p)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(started) != 1 {
		t.Fatalf("Start launched %d processes for one reserved key, want 1", len(started))
	}
	if got, ok := s.Get(cmd.Key); !ok || got != started[0] {
		t.Fatal("registry does not contain the one started process")
	}
	s.StopAll(time.Second)
}

func TestSupervisorSupportsDistinctProcessKeys(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test command uses /bin/sleep")
	}
	s := New(nil)
	for _, key := range []string{"ffmpeg:s1", "ffmpeg:s2"} {
		if _, err := s.Start(context.Background(), Cmd{
			Name: "ffmpeg", Key: key, Path: "/bin/sleep", Args: []string{"30"},
			LogPath: filepath.Join(t.TempDir(), key+".log"),
		}); err != nil {
			t.Fatalf("Start(%s): %v", key, err)
		}
	}
	if _, ok := s.Get("ffmpeg:s1"); !ok {
		t.Fatal("first process missing from registry")
	}
	if _, ok := s.Get("ffmpeg:s2"); !ok {
		t.Fatal("second process missing from registry")
	}
	s.StopAll(time.Second)
}
