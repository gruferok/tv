package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"orc/internal/store"
)

// fromRecord — перевод записи из БД в публичный вид. Здесь важно, что ResultJSON
// превращается в Result именно как сырое JSON: иначе морда получит строку
// вместо объекта.
func TestFromRecord(t *testing.T) {
	started := time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC)
	finished := started.Add(30 * time.Second)
	r := store.JobRecord{
		ID: "job_1", Kind: "scan", State: "done", Progress: 1,
		Message: "готово", StartedAt: started, FinishedAt: finished,
		ResultJSON: `{"files":42}`,
	}
	j := fromRecord(r)
	if j.ID != "job_1" || j.Kind != "scan" || j.State != "done" {
		t.Fatalf("поля не перенесены: %+v", j)
	}
	if j.Progress != 1 {
		t.Fatalf("Progress = %v, ожидалось 1", j.Progress)
	}
	var payload struct{ Files int }
	if err := json.Unmarshal(j.Result, &payload); err != nil {
		t.Fatalf("Result не разбирается как JSON: %v (%s)", err, j.Result)
	}
	if payload.Files != 42 {
		t.Fatalf("Result = %s, ожидалось {\"files\":42}", j.Result)
	}
}

func TestFromRecordEmptyResult(t *testing.T) {
	j := fromRecord(store.JobRecord{ID: "job_2", Kind: "scan", State: "queued"})
	if len(j.Result) != 0 {
		t.Fatalf("Result = %s, ожидалось пусто", j.Result)
	}
}

// safeRun ловит панику задачи: очередь общая, и паникующая задача не должна
// уносить весь менеджер.
func TestSafeRunCatchesPanic(t *testing.T) {
	rep := &nullReporter{}
	res, err := safeRun(context.Background(), func(ctx context.Context, r Reporter) (any, error) {
		panic("сломалось")
	}, rep)
	if err == nil {
		t.Fatal("safeRun должен вернуть ошибку при панике")
	}
	if res != nil {
		t.Fatalf("res = %v, ожидалось nil", res)
	}
}

func TestSafeRunPassesResult(t *testing.T) {
	rep := &nullReporter{}
	res, err := safeRun(context.Background(), func(ctx context.Context, r Reporter) (any, error) {
		r.Progress(0.5, "середина")
		return map[string]any{"ok": true}, nil
	}, rep)
	if err != nil {
		t.Fatalf("safeRun: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["ok"] != true {
		t.Fatalf("res = %v, ожидалось map[ok:true]", res)
	}
	if len(rep.calls) != 1 || rep.calls[0].p != 0.5 {
		t.Fatalf("прогресс не долетел: %+v", rep.calls)
	}
}

func TestSafeRunPropagatesError(t *testing.T) {
	rep := &nullReporter{}
	sentinel := errors.New("нет сети")
	if _, err := safeRun(context.Background(), func(ctx context.Context, r Reporter) (any, error) {
		return nil, sentinel
	}, rep); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, ожидался sentinel", err)
	}
}

type progressCall struct {
	p   float64
	msg string
}

type nullReporter struct{ calls []progressCall }

func (n *nullReporter) Progress(p float64, msg string) {
	n.calls = append(n.calls, progressCall{p: p, msg: msg})
}

// TestSubmitAfterStopDoesNotPanic — воспроизведённый баг: Stop закрывал очередь,
// и любой Submit после него падал с «send on closed channel», унося весь orc
// (менеджер живёт столько же, сколько процесс, а задачи ставят API и расписание).
func TestSubmitAfterStopDoesNotPanic(t *testing.T) {
	m := NewManager(nil, nil, 1)
	m.Start(context.Background())
	m.Stop()

	id := m.Submit("scan", func(ctx context.Context, r Reporter) (any, error) { return nil, nil })
	if id == "" {
		t.Fatal("Submit после Stop вернул пустой id")
	}
	j, ok := m.Get(id)
	if !ok {
		t.Fatalf("задача %s не найдена", id)
	}
	if j.State != "failed" {
		t.Errorf("состояние = %q, ожидалось failed", j.State)
	}
	if j.Message == "" {
		t.Error("у отклонённой задачи нет сообщения — клиент не поймёт, почему пусто")
	}
}

// TestStopIsIdempotent — повторный Stop раньше давал «close of closed channel»
// (паника при выключении orc: сигнал приходит и от API, и от завершения процесса).
func TestStopIsIdempotent(t *testing.T) {
	m := NewManager(nil, nil, 2)
	m.Start(context.Background())
	m.Stop()
	m.Stop()
	m.Stop()
}

// TestStopWaitsForRunningTask — Stop не должен возвращаться раньше задач:
// иначе orc закрывает БД и лог под работающим сканом.
func TestStopWaitsForRunningTask(t *testing.T) {
	m := NewManager(nil, nil, 1)
	m.Start(context.Background())
	done := make(chan struct{})
	m.Submit("scan", func(ctx context.Context, r Reporter) (any, error) {
		time.Sleep(50 * time.Millisecond)
		close(done)
		return nil, nil
	})
	// Дать воркеру забрать задачу.
	time.Sleep(20 * time.Millisecond)
	m.Stop()
	select {
	case <-done:
	default:
		t.Fatal("Stop вернулся раньше, чем задача завершилась")
	}
}

// TestFinishedTasksArePruned — m.tasks раньше рос монотонно (5 задач → 5 записей
// навсегда), а каждая тащит копию Job с Result.
func TestFinishedTasksArePruned(t *testing.T) {
	m := NewManager(nil, nil, 4)
	m.Start(context.Background())
	defer m.Stop()
	for i := 0; i < maxFinishedTasks+40; i++ {
		m.Submit("scan", func(ctx context.Context, r Reporter) (any, error) {
			return map[string]any{"n": i}, nil
		})
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.RLock()
		n := len(m.tasks)
		m.mu.RUnlock()
		if n <= maxFinishedTasks {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.mu.RLock()
	n := len(m.tasks)
	m.mu.RUnlock()
	t.Fatalf("в памяти %d задач, ожидалось ≤ %d", n, maxFinishedTasks)
}
