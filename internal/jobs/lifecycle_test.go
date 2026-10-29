package jobs

import (
	"context"
	"sync"
	"testing"
)

func TestConcurrentSubmitAndStopIsSafe(t *testing.T) {
	m := NewManager(nil, nil, 2)
	m.Start(context.Background())

	var submitters sync.WaitGroup
	for i := 0; i < 100; i++ {
		submitters.Add(1)
		go func() {
			defer submitters.Done()
			m.Submit("test", func(ctx context.Context, _ Reporter) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		}()
	}
	go m.Stop()
	submitters.Wait()
	m.Stop()
}
