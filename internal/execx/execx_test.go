package execx

import (
	"context"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestSupervisorHelperProcess(t *testing.T) {
	if os.Getenv("ORC_EXECX_HELPER") != "1" {
		return
	}
	time.Sleep(2 * time.Second)
	os.Exit(0)
}

func helperCommand(key string) Cmd {
	return Cmd{
		Name: "helper", Key: key, Group: "helpers", MaxConcurrent: 1,
		Path: os.Args[0], Args: []string{"-test.run=^TestSupervisorHelperProcess$"},
		Env: append(os.Environ(), "ORC_EXECX_HELPER=1"),
	}
}

func TestStartSerializesKeysAndGroupLimit(t *testing.T) {
	s := New(nil)
	var wg sync.WaitGroup
	var mu sync.Mutex
	started := 0
	var first *Process
	for i := 0; i < 12; i++ {
		key := "helper-" + strconv.Itoa(i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := s.Start(context.Background(), helperCommand(key))
			if err == nil {
				mu.Lock()
				started++
				first = p
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if first != nil {
		_ = first.Stop(2 * time.Second)
	}
	if started != 1 {
		t.Fatalf("started %d concurrent processes, want exactly 1", started)
	}
}

func TestStartRejectsDuplicateKey(t *testing.T) {
	s := New(nil)
	cmd := helperCommand("same")
	p, err := s.Start(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(2 * time.Second)
	if _, err := s.Start(context.Background(), cmd); err == nil {
		t.Fatal("duplicate key was accepted")
	}
}
