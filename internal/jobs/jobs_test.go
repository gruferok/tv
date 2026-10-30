package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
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

// C20: Submit после Stop раньше слал в закрытый канал → паника
// «send on closed channel» роняла весь orc. Теперь задача помечается failed,
// а id всё равно возвращается клиенту.
func TestSubmitAfterStopDoesNotPanic(t *testing.T) {
	m := NewManager(nil, nil, 1)
	m.Start(context.Background())
	m.Stop()

	id := "" // паника уронила бы тест целиком
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Submit после Stop паникует: %v", r)
			}
		}()
		id = m.Submit("scan", func(ctx context.Context, r Reporter) (any, error) { return nil, nil })
	}()
	if id == "" {
		t.Fatal("Submit после Stop не вернул id")
	}
	job, ok := m.Get(id)
	if !ok {
		t.Fatalf("задача %s не найдена", id)
	}
	if job.State != "failed" {
		t.Fatalf("состояние %q, ожидалось failed", job.State)
	}
	// Повторный Stop не должен паниковать.
	m.Stop()
}

// C20: задача, стоящая в очереди на момент Stop, не должна выполняться —
// иначе «скан» продолжал работать после остановки orc.
func TestQueuedTaskCancelledOnStop(t *testing.T) {
	m := NewManager(nil, nil, 1)
	m.Start(context.Background())
	block := make(chan struct{})
	started := make(chan struct{})
	first := m.Submit("slow", func(ctx context.Context, r Reporter) (any, error) {
		close(started)
		<-block
		return nil, nil
	})
	<-started

	ran := int32(0)
	second := m.Submit("scan", func(ctx context.Context, r Reporter) (any, error) {
		atomic.AddInt32(&ran, 1)
		return nil, nil
	})
	close(block)
	m.Stop()

	if got := atomic.LoadInt32(&ran); got != 0 {
		t.Fatalf("задача из очереди выполнилась после Stop (%d запусков)", got)
	}
	job, ok := m.Get(second)
	if !ok {
		t.Fatalf("задача %s потеряна", second)
	}
	if job.State != "cancelled" {
		t.Fatalf("состояние %q, ожидалось cancelled", job.State)
	}
	if j, _ := m.Get(first); j.State != "done" {
		t.Fatalf("текущая задача должна была завершиться: %q", j.State)
	}
}

// C20: карта завершённых задач ограничена (maxFinished), память не растёт вечно.
func TestFinishedTasksArePruned(t *testing.T) {
	m := NewManager(nil, nil, 2)
	m.Start(context.Background())
	/* Пачками: очередь вмещает 64 задачи, и Submit вне пачки честно отвечает
	   «переполнено» — для проверки ужатия нужны реально выполненные задачи. */
	const batch = 50
	const total = maxFinished * 3
	for submitted := 0; submitted < total; submitted += batch {
		done := make(chan struct{}, batch)
		for i := 0; i < batch; i++ {
			m.Submit("noop", func(ctx context.Context, r Reporter) (any, error) {
				done <- struct{}{}
				return nil, nil
			})
		}
		for i := 0; i < batch; i++ {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("пачка %d: выполнено только %d из %d", submitted/batch, i, batch)
			}
		}
	}
	m.Stop()
	deadline := time.Now().Add(3 * time.Second)
	for {
		m.mu.RLock()
		n := len(m.tasks)
		m.mu.RUnlock()
		if n <= maxFinished {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("в памяти %d задач, предел %d", n, maxFinished)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
