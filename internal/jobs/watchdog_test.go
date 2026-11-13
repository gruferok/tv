package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWatchdogExponentialBackoffAndRecovery(t *testing.T) {
	wd := NewWatchdog(nil, 5*time.Second, time.Second, 16*time.Second)

	healthy := false
	restartShouldFail := true
	restartCalls := 0

	wd.Register(WatchTarget{
		Name: "browser",
		Check: func(context.Context) error {
			if healthy {
				return nil
			}
			return errors.New("процесс Chrome упал")
		},
		Restart: func(context.Context) error {
			restartCalls++
			if restartShouldFail {
				return errors.New("не удалось запустить Chrome")
			}
			healthy = true
			return nil
		},
	})

	t0 := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

	// Попытка 1: неудача → backoff 1 с.
	wd.Step(context.Background(), t0)
	s1 := wd.Snapshot()["browser"]
	if restartCalls != 1 || s1.State != "degraded" || !s1.NextRetryAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("после 1-го сбоя ожидался backoff 1 с, получено: calls=%d state=%+v", restartCalls, s1)
	}

	// Слишком рано (+500 мс): повторного запуска нет.
	wd.Step(context.Background(), t0.Add(500*time.Millisecond))
	if restartCalls != 1 {
		t.Fatalf("перезапуск не должен вызываться до истечения backoff, calls=%d", restartCalls)
	}

	// Попытка 2 на t0+1s: снова неудача → backoff 2 с (до t0+3s).
	t1 := t0.Add(time.Second)
	wd.Step(context.Background(), t1)
	s2 := wd.Snapshot()["browser"]
	if restartCalls != 2 || !s2.NextRetryAt.Equal(t1.Add(2*time.Second)) {
		t.Fatalf("после 2-го сбоя ожидался backoff 2 с, получено: calls=%d state=%+v", restartCalls, s2)
	}

	// Попытка 3 на t0+3s: теперь перезапуск успешен → статус ok, счётчик Restarts=1.
	restartShouldFail = false
	t2 := t1.Add(2 * time.Second)
	wd.Step(context.Background(), t2)
	s3 := wd.Snapshot()["browser"]
	if restartCalls != 3 || s3.State != "ok" || s3.Restarts != 1 || s3.Failures != 0 {
		t.Fatalf("ожидалось восстановление службы со счётчиком Restarts=1, получено: %+v", s3)
	}
}
