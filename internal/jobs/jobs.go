// Package jobs — очередь фоновых задач (скан, постеры, прогрев, очистка) — docs/06 §12.
//
// Свойства, которые нам важны:
//   - состояние задачи переживает перезапуск orc (пишется в таблицу job);
//   - API отдаёт прогресс (GET /api/v1/jobs/{id}) — клиент рисует прогрессбар;
//   - «зависшие» задачи (state=running) при старте помечаются failed, а не висят вечно;
//   - число одновременных задач ограничено (workers), чтобы скан не съел канал ТВ.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"orc/internal/log"
	"orc/internal/store"
)

// Reporter — как задача сообщает о прогрессе.
type Reporter interface {
	// Progress: p — 0..1, msg — человекочитаемое «Сканирую D:\Movies».
	Progress(p float64, msg string)
}

// Func — тело задачи. Возвращаемое значение сохраняется как result (JSON).
type Func func(ctx context.Context, rep Reporter) (any, error)

// Job — публичное представление задачи (совпадает с ответом GET /api/v1/jobs/{id}).
type Job struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	State      string          `json:"state"` // queued|running|done|failed|cancelled
	Progress   float64         `json:"progress"`
	Message    string          `json:"message"`
	StartedAt  time.Time       `json:"startedAt"`
	FinishedAt time.Time       `json:"finishedAt"`
	Result     json.RawMessage `json:"result"`
}

type task struct {
	id   string
	kind string
	fn   Func
}

type taskState struct {
	job      Job
	lastSave time.Time
	mu       sync.Mutex
}

// Manager — очередь и пул исполнителей.
type Manager struct {
	st      *store.Store
	lg      *log.Logger
	workers int

	queue chan *task

	mu      sync.RWMutex
	tasks   map[string]*taskState
	stopped bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// maxFinishedTasks — сколько завершённых задач держим в памяти. Раньше m.tasks
// рос монотонно: за неделю работы скан/постеры/прогрев оставляли тысячи записей,
// и каждая тащила копию Job с Result (находка 6, 9). Историю всё равно отдаёт БД
// (List), в памяти нужны только свежие.
const maxFinishedTasks = 128

// NewManager создаёт менеджер. workers — сколько задач выполняем одновременно.
func NewManager(st *store.Store, lg *log.Logger, workers int) *Manager {
	if workers <= 0 {
		workers = 2
	}
	return &Manager{
		st: st, lg: lg, workers: workers,
		queue: make(chan *task, 64),
		tasks: map[string]*taskState{},
	}
}

// Start поднимает воркеров и помечает «зависшие» задачи прошлого запуска.
func (m *Manager) Start(parent context.Context) {
	m.ctx, m.cancel = context.WithCancel(parent)
	if m.st != nil {
		if n, err := m.st.Jobs.MarkRunningAsFailed(context.Background(), "orc был перезапущен во время выполнения"); err == nil && n > 0 && m.lg != nil {
			m.lg.Warn("задачи прошлого запуска помечены failed", "count", n)
		}
	}
	for i := 0; i < m.workers; i++ {
		m.wg.Add(1)
		go m.worker(i)
	}
}

// Stop останавливает воркеров и дожидается их.
//
// Раньше здесь был close(m.queue): повторный Stop закрывал канал второй раз
// («close of closed channel»), а Submit после Stop отправлял в закрытый канал
// («send on closed channel») — оба случая роняли orc целиком. Теперь Stop
// идемпотентен, очередь не закрывается, а воркеры выходят по отмене контекста.
func (m *Manager) Stop() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		m.wg.Wait()
		return
	}
	m.stopped = true
	m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
}

// Submit ставит задачу в очередь и возвращает её id.
func (m *Manager) Submit(kind string, fn Func) string {
	id := store.NewID("j")
	ts := &taskState{job: Job{ID: id, Kind: kind, State: "queued", Message: "в очереди", Progress: 0}}
	m.mu.Lock()
	stopped := m.stopped
	m.tasks[id] = ts // даже отклонённую видно в GET /jobs/{id}: клиент узнаёт причину
	m.mu.Unlock()
	m.prune()
	if stopped {
		// orc выключается: задача не будет выполнена, но падать нельзя.
		ts.mu.Lock()
		ts.job.State = "failed"
		ts.job.Message = "orc останавливается, задача не запущена"
		ts.job.FinishedAt = time.Now().UTC()
		ts.mu.Unlock()
		m.persist(ts, true)
		if m.lg != nil {
			m.lg.Warn("задача отклонена: менеджер остановлен", "kind", kind)
		}
		return id
	}
	m.persist(ts, true)

	select {
	case m.queue <- &task{id: id, kind: kind, fn: fn}:
	default:
		// Очередь переполнена — честно говорим об этом, а не теряем задачу молча.
		ts.mu.Lock()
		ts.job.State = "failed"
		ts.job.Message = "очередь задач переполнена, попробуйте позже"
		ts.job.FinishedAt = time.Now().UTC()
		ts.mu.Unlock()
		m.persist(ts, true)
		if m.lg != nil {
			m.lg.Warn("задача отклонена: очередь переполнена", "kind", kind)
		}
	}
	return id
}

// Get возвращает состояние задачи.
func (m *Manager) Get(id string) (Job, bool) {
	m.mu.RLock()
	ts, ok := m.tasks[id]
	m.mu.RUnlock()
	if ok {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		return ts.job, true
	}
	// Задача из прошлого запуска — отдаём из БД.
	if m.st != nil {
		rec, err := m.st.Jobs.Get(context.Background(), id)
		if err == nil {
			return fromRecord(rec), true
		}
	}
	return Job{}, false
}

// List отдаёт последние задачи (память + БД).
func (m *Manager) List(limit int) []Job {
	if limit <= 0 {
		limit = 20
	}
	var out []Job
	if m.st != nil {
		recs, err := m.st.Jobs.List(context.Background(), limit)
		if err == nil {
			for _, r := range recs {
				out = append(out, fromRecord(r))
			}
		}
	}
	return out
}

func (m *Manager) worker(n int) {
	defer m.wg.Done()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-m.queue:
			m.run(t)
		}
	}
}

// prune убирает самые старые завершённые задачи, когда их накопилось больше
// maxFinishedTasks. Вызывается после завершения задачи, под m.mu.
func (m *Manager) prune() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.tasks) <= maxFinishedTasks {
		return
	}
	var finished []string
	finishedAt := map[string]time.Time{}
	for id, ts := range m.tasks {
		ts.mu.Lock()
		state, at := ts.job.State, ts.job.FinishedAt
		ts.mu.Unlock()
		if state == "done" || state == "failed" || state == "cancelled" {
			finished = append(finished, id)
			finishedAt[id] = at
		}
	}
	overflow := len(m.tasks) - maxFinishedTasks
	if overflow <= 0 {
		return
	}
	// Простейшая сортировка вставками: список маленький (десятки), зато без sort.Strings
	// по ключу-времени и без лишних зависимостей.
	for i := 1; i < len(finished); i++ {
		for j := i; j > 0 && finishedAt[finished[j]].Before(finishedAt[finished[j-1]]); j-- {
			finished[j], finished[j-1] = finished[j-1], finished[j]
		}
	}
	for _, id := range finished {
		if overflow == 0 {
			break
		}
		delete(m.tasks, id)
		overflow--
	}
}

func (m *Manager) run(t *task) {
	m.mu.RLock()
	ts := m.tasks[t.id]
	m.mu.RUnlock()
	if ts == nil {
		return
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ts.mu.Lock()
	ts.job.State = "running"
	ts.job.StartedAt = time.Now().UTC()
	ts.job.Message = "выполняется"
	ts.mu.Unlock()
	m.persist(ts, true)

	rep := &reporter{m: m, ts: ts}
	result, err := safeRun(ctx, t.fn, rep)

	ts.mu.Lock()
	ts.job.FinishedAt = time.Now().UTC()
	ts.job.Progress = 1
	if err != nil {
		ts.job.State = "failed"
		ts.job.Message = err.Error()
	} else {
		ts.job.State = "done"
		ts.job.Message = "готово"
		if result != nil {
			if b, merr := json.Marshal(result); merr == nil {
				ts.job.Result = b
			}
		}
	}
	ts.mu.Unlock()
	m.persist(ts, true)
	m.prune()
	if m.lg != nil {
		attrs := []any{"kind", t.kind, "job", t.id}
		if err != nil {
			m.lg.Warn("задача завершилась с ошибкой", append(attrs, "err", err.Error())...)
		} else {
			m.lg.Info("задача завершена", attrs...)
		}
	}
}

// safeRun защищает воркера от паники внутри задачи (иначе упал бы весь orc).
func safeRun(ctx context.Context, fn Func, rep Reporter) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("внутренняя ошибка задачи: %v", r)
		}
	}()
	return fn(ctx, rep)
}

// persist сохраняет задачу в БД. force=true — писать немедленно (смена состояния),
// иначе — не чаще раза в секунду (прогресс).
func (m *Manager) persist(ts *taskState, force bool) {
	if m.st == nil {
		return
	}
	ts.mu.Lock()
	if !force && time.Since(ts.lastSave) < time.Second {
		ts.mu.Unlock()
		return
	}
	j := ts.job
	ts.lastSave = time.Now()
	ts.mu.Unlock()

	rec := store.JobRecord{
		ID: j.ID, Kind: j.Kind, State: j.State, Progress: j.Progress, Message: j.Message,
		StartedAt: j.StartedAt, FinishedAt: j.FinishedAt, ResultJSON: string(j.Result),
	}
	if err := m.st.Jobs.Save(context.Background(), rec); err != nil && m.lg != nil {
		m.lg.Warn("не удалось сохранить задачу", "job", j.ID, "err", err.Error())
	}
}

func fromRecord(r store.JobRecord) Job {
	var res json.RawMessage
	if r.ResultJSON != "" {
		res = json.RawMessage(r.ResultJSON)
	}
	return Job{
		ID: r.ID, Kind: r.Kind, State: r.State, Progress: r.Progress, Message: r.Message,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Result: res,
	}
}

// reporter — реализация Reporter для конкретной задачи.
type reporter struct {
	m  *Manager
	ts *taskState
}

func (r *reporter) Progress(p float64, msg string) {
	if p < 0 {
		p = 0
	}
	if p > 1 {
		p = 1
	}
	r.ts.mu.Lock()
	r.ts.job.Progress = p
	if msg != "" {
		r.ts.job.Message = msg
	}
	r.ts.mu.Unlock()
	r.m.persist(r.ts, false)
}
