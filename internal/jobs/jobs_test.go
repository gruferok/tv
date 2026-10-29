package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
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

// TestSubmitAfterStopNoPanic — Stop идемпотентен, а Submit после Stop
// честно отклоняет задачу вместо паники «send on closed channel»
// (R7-8, агент1 H3, агент2 H5/L5, R9-15, агент6 №20).
func TestSubmitAfterStopNoPanic(t *testing.T) {
	m := NewManager(nil, nil, 1)
	m.Start(context.Background())
	m.Stop()
	m.Stop() // повторный Stop не паникует (идемпотентность)

	id := m.Submit("kind", func(context.Context, Reporter) (any, error) { return nil, nil })
	job, ok := m.Get(id)
	if !ok {
		t.Fatalf("задача %s не зарегистрирована после Stop", id)
	}
	if job.State != "failed" {
		t.Fatalf("state = %q, ожидался failed", job.State)
	}
}

// TestSubmitConcurrentWithStop — параллельные Submit против Stop: до фикса
// close(queue) при живой отправке паниковал (гонка воспроизведена агентом 1 H2).
func TestSubmitConcurrentWithStop(t *testing.T) {
	m := NewManager(nil, nil, 2)
	m.Start(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Submit("kind", func(context.Context, Reporter) (any, error) {
				time.Sleep(2 * time.Millisecond)
				return nil, nil
			})
		}()
	}
	time.Sleep(5 * time.Millisecond)
	m.Stop()
	wg.Wait()
}
