package jobs

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestStopIsIdempotentAndConcurrentSubmitSafe(t *testing.T) {
	m := NewManager(nil, nil, 2)
	m.Start(context.Background())
	var submitters sync.WaitGroup
	for i := 0; i < 100; i++ {
		submitters.Add(1)
		go func() {
			defer submitters.Done()
			m.Submit("test", func(context.Context, Reporter) (any, error) { return nil, nil })
		}()
	}
	stopped := make(chan struct{})
	go func() { m.Stop(); close(stopped) }()
	submitters.Wait()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not finish")
	}
	m.Stop()
	if id := m.Submit("after-stop", func(context.Context, Reporter) (any, error) { return nil, nil }); id != "" {
		t.Fatalf("Submit after Stop returned id %q", id)
	}
}
