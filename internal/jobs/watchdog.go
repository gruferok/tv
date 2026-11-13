package jobs

import (
	"context"
	"sync"
	"time"

	"orc/internal/log"
)

// WatchTarget — наблюдаемая служба для Watchdog (P-30).
type WatchTarget struct {
	Name    string
	Check   func(ctx context.Context) error
	Restart func(ctx context.Context) error
}

// WatchServiceState — снимок состояния одной службы под надзором Watchdog.
type WatchServiceState struct {
	Name          string    `json:"name"`
	State         string    `json:"state"` // ok | degraded | down
	Reason        string    `json:"reason,omitempty"`
	Failures      int       `json:"failures"`
	Restarts      int       `json:"restarts"`
	NextRetryAt   time.Time `json:"nextRetryAt,omitempty"`
	LastCheckAt   time.Time `json:"lastCheckAt,omitempty"`
	LastRestartAt time.Time `json:"lastRestartAt,omitempty"`
}

type watchedEntry struct {
	target WatchTarget
	state  WatchServiceState
}

// Watchdog периодически опрашивает дочерние службы и перезапускает упавшие
// с экспоненциальным backoff (base → 2×base → … → maxBackoff).
type Watchdog struct {
	lg         *log.Logger
	interval   time.Duration
	baseDelay  time.Duration
	maxBackoff time.Duration

	mu       sync.RWMutex
	order    []string
	entries  map[string]*watchedEntry
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewWatchdog создаёт супервизор состояния и автоперезапуска служб.
func NewWatchdog(lg *log.Logger, interval, baseDelay, maxBackoff time.Duration) *Watchdog {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if baseDelay <= 0 {
		baseDelay = time.Second
	}
	if maxBackoff < baseDelay {
		maxBackoff = 60 * time.Second
	}
	return &Watchdog{
		lg:         lg,
		interval:   interval,
		baseDelay:  baseDelay,
		maxBackoff: maxBackoff,
		entries:    map[string]*watchedEntry{},
		stopCh:     make(chan struct{}),
	}
}

// Backoff вычисляет паузу перед следующей попыткой перезапуска (attempt ≥ 1 → base × 2^(attempt-1)).
func (w *Watchdog) Backoff(attempt int) time.Duration {
	if attempt <= 1 {
		return w.baseDelay
	}
	shift := attempt - 1
	if shift > 16 {
		return w.maxBackoff
	}
	d := w.baseDelay << shift
	if d <= 0 || d > w.maxBackoff {
		return w.maxBackoff
	}
	return d
}

// Register добавляет службу под наблюдение Watchdog.
func (w *Watchdog) Register(target WatchTarget) {
	if w == nil || target.Name == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, exists := w.entries[target.Name]; !exists {
		w.order = append(w.order, target.Name)
	}
	w.entries[target.Name] = &watchedEntry{
		target: target,
		state: WatchServiceState{
			Name:  target.Name,
			State: "ok",
		},
	}
}

// Start запускает фоновый цикл проверок до отмены ctx или вызова Stop().
func (w *Watchdog) Start(ctx context.Context) {
	if w == nil {
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		w.Step(ctx, time.Now().UTC())
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stopCh:
				return
			case now := <-ticker.C:
				w.Step(ctx, now.UTC())
			}
		}
	}()
}

// Stop останавливает фоновый цикл Watchdog и дожидается завершения текущего шага.
func (w *Watchdog) Stop() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() { close(w.stopCh) })
	w.wg.Wait()
}

// Step выполняет один синхронный обход всех зарегистрированных служб на момент времени now.
func (w *Watchdog) Step(ctx context.Context, now time.Time) {
	if w == nil {
		return
	}
	w.mu.RLock()
	names := append([]string(nil), w.order...)
	targets := make([]WatchTarget, 0, len(names))
	for _, n := range names {
		if e := w.entries[n]; e != nil {
			targets = append(targets, e.target)
		}
	}
	w.mu.RUnlock()

	for _, t := range targets {
		if t.Check == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := t.Check(cctx)
		cancel()

		if err == nil {
			w.mu.Lock()
			if e := w.entries[t.Name]; e != nil {
				e.state.State = "ok"
				e.state.Reason = ""
				e.state.Failures = 0
				e.state.NextRetryAt = time.Time{}
				e.state.LastCheckAt = now
			}
			w.mu.Unlock()
			continue
		}

		var shouldRestart bool
		var attempt int
		w.mu.Lock()
		if e := w.entries[t.Name]; e != nil {
			e.state.LastCheckAt = now
			e.state.Reason = err.Error()
			if e.state.State == "ok" {
				e.state.State = "degraded"
			}
			if t.Restart != nil && (e.state.NextRetryAt.IsZero() || !now.Before(e.state.NextRetryAt)) {
				shouldRestart = true
				e.state.Failures++
				attempt = e.state.Failures
			} else if t.Restart == nil {
				e.state.State = "degraded"
			}
		}
		w.mu.Unlock()

		if !shouldRestart {
			continue
		}

		rctx, rcancel := context.WithTimeout(ctx, 6*time.Second)
		rerr := t.Restart(rctx)
		rcancel()

		w.mu.Lock()
		if e := w.entries[t.Name]; e != nil {
			if rerr == nil {
				e.state.Restarts++
				e.state.LastRestartAt = now
				e.state.State = "ok"
				e.state.Reason = ""
				e.state.Failures = 0
				e.state.NextRetryAt = time.Time{}
				if w.lg != nil {
					w.lg.Info("watchdog перезапустил службу", "service", t.Name, "restarts", e.state.Restarts)
				}
			} else {
				delay := w.Backoff(attempt)
				e.state.State = "degraded"
				e.state.Reason = rerr.Error()
				e.state.NextRetryAt = now.Add(delay)
				if w.lg != nil {
					w.lg.Warn("watchdog: перезапуск службы не удался, отложен по backoff",
						"service", t.Name, "attempt", attempt, "backoff", delay.String(), "err", rerr.Error())
				}
			}
		}
		w.mu.Unlock()
	}
}

// Snapshot возвращает копию статусов всех наблюдаемых служб.
func (w *Watchdog) Snapshot() map[string]WatchServiceState {
	out := map[string]WatchServiceState{}
	if w == nil {
		return out
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	for k, e := range w.entries {
		out[k] = e.state
	}
	return out
}
