// Package execx — запуск и надзор дочерних процессов (ffmpeg, torrserver, sing-box).
//
// Зачем отдельный пакет: одинаковые требования к дочерним процессам —
//   - лог процесса пишется в свой файл (logs/ffmpeg-*.log, logs/torrserver.log, logs/core.log);
//   - graceful stop (SIGTERM/TerminateProcess) с таймаутом, затем kill;
//   - состояние и код возврата доступны API (для индикаторов на ТВ);
//   - на Windows не показывать окно консоли (CREATE_NO_WINDOW) — иначе чёрные окна поверх ТВ.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"orc/internal/log"
)

// Cmd — описание запускаемой программы.
type Cmd struct {
	Name string // что запускаем: "ffmpeg", "torrserver", "singbox"
	/* Key — ключ процесса в реестре супервизора (по умолчанию Name). Нужен там,
	   где один и тот же бинарник живёт во многих экземплярах: у HLS ключ — это
	   идентификатор сессии. Пока ключом было имя, второй ffmpeg получал
	   «ffmpeg уже запущен», а выход любого из них удалял запись по имени и мог
	   осиротить чужой живой процесс (ревью 29.10.2026, блокер B-3). */
	Key     string // ключ в реестре; пусто — берётся Name
	Path    string // путь к бинарнику (может быть пустым — тогда ищем в PATH)
	Args    []string
	Dir     string   // рабочий каталог
	Env     []string // дополнительные переменные окружения
	LogPath string   // файл лога процесса (пусто — писать в лог orc)
}

// Process — запущенный процесс с метаданными.
type Process struct {
	Key     string
	Cmd     *exec.Cmd
	Started time.Time

	mu       sync.Mutex
	done     chan struct{}
	exitErr  error
	logPath  string
	pid      int
	killFunc func()
}

// Supervisor ведёт реестр запущенных процессов по ключу (ffmpeg, torrserver, singbox).
type Supervisor struct {
	lg    *log.Logger
	mu    sync.Mutex
	procs map[string]*Process
	/* pending — ключи, по которым процесс уже стартует, но ещё не попал в procs.
	   Без этого два одновременных Start с одним ключом проходили проверку на дубль
	   оба: между проверкой и записью в реестр мьютекс не держится. */
	pending map[string]struct{}
}

// New создаёт супервизор.
func New(lg *log.Logger) *Supervisor {
	return &Supervisor{lg: lg, procs: map[string]*Process{}, pending: map[string]struct{}{}}
}

// Start запускает процесс и регистрирует его под ключом c.Key (пусто — c.Name).
// Если процесс с таким ключом уже запущен — возвращается ошибка (защита от дублей).
func (s *Supervisor) Start(ctx context.Context, c Cmd) (*Process, error) {
	key := c.Key
	if key == "" {
		key = c.Name
	}
	if c.Path == "" {
		path, err := LookPath(c.Name + extFor(runtime.GOOS))
		if err != nil {
			return nil, err
		}
		c.Path = path
	}
	if _, err := os.Stat(c.Path); err != nil {
		return nil, fmt.Errorf("execx: %s не найден по пути %s: %w", c.Name, c.Path, err)
	}
	if err := s.reserve(key); err != nil {
		return nil, err
	}
	defer s.unreserve(key)

	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin = nil

	writer := os.Stdout
	var logFile *os.File
	if c.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(c.LogPath), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(c.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		logFile = f
		writer = f
	}
	cmd.Stdout, cmd.Stderr = writer, writer
	setProcAttrs(cmd) // платформенные атрибуты (Windows: без окна консоли)

	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, fmt.Errorf("execx: не удалось запустить %s: %w", c.Name, err)
	}
	p := &Process{
		Key: key, Cmd: cmd, Started: time.Now().UTC(),
		done: make(chan struct{}), logPath: c.LogPath, pid: cmd.Process.Pid,
	}
	// Регистрируем ДО старта горутины-наблюдателя: иначе быстрый выход успевал
	// удалить запись раньше, чем мы её кладём, и в реестре оставался труп.
	s.mu.Lock()
	s.procs[key] = p
	s.mu.Unlock()
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.exitErr = err
		p.mu.Unlock()
		if logFile != nil {
			_ = logFile.Close()
		}
		close(p.done)
		s.mu.Lock()
		// Удаляем только СВОЮ запись: если ключ переиспользовали (сессию закрыли и
		// открыли заново), в реестре уже другой процесс — его трогать нельзя.
		if s.procs[key] == p {
			delete(s.procs, key)
		}
		s.mu.Unlock()
		if s.lg != nil {
			s.lg.Warn("дочерний процесс завершился", "proc", c.Name, "key", key, "pid", p.pid, "err", errString(err))
		}
	}()

	if s.lg != nil {
		s.lg.Info("дочерний процесс запущен", "proc", c.Name, "key", key, "pid", p.pid, "log", c.LogPath)
	}
	if ctx != nil && ctx.Err() != nil {
		_ = p.Stop(2 * time.Second)
		return p, ctx.Err()
	}
	return p, nil
}

// reserve занимает ключ под стартующий процесс (защита от двух одновременных Start).
func (s *Supervisor) reserve(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.procs[key]; ok && p.Running() {
		return fmt.Errorf("execx: %s уже запущен (pid %d)", key, p.PID())
	}
	if _, busy := s.pending[key]; busy {
		return fmt.Errorf("execx: %s уже запускается", key)
	}
	s.pending[key] = struct{}{}
	return nil
}

// unreserve снимает бронь ключа (идемпотентно).
func (s *Supervisor) unreserve(key string) {
	s.mu.Lock()
	delete(s.pending, key)
	s.mu.Unlock()
}

// Count возвращает число процессов в реестре (для диагностики и тестов).
func (s *Supervisor) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.procs)
}

// Get возвращает процесс по ключу.
func (s *Supervisor) Get(key string) (*Process, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[key]
	return p, ok
}

// Stop останавливает процесс по ключу (если он запущен).
func (s *Supervisor) Stop(key string, grace time.Duration) error {
	p, ok := s.Get(key)
	if !ok {
		return nil
	}
	return p.Stop(grace)
}

// StopAll останавливает все процессы (при выключении orc).
func (s *Supervisor) StopAll(grace time.Duration) {
	s.mu.Lock()
	procs := make([]*Process, 0, len(s.procs))
	for _, p := range s.procs {
		procs = append(procs, p)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func(p *Process) { defer wg.Done(); _ = p.Stop(grace) }(p)
	}
	wg.Wait()
}

// PID возвращает идентификатор процесса.
func (p *Process) PID() int { return p.pid }

// LogPath возвращает путь файла лога процесса.
func (p *Process) LogPath() string { return p.logPath }

// Running сообщает, работает ли процесс.
func (p *Process) Running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// Done закрывается при завершении процесса.
func (p *Process) Done() <-chan struct{} { return p.done }

// ExitErr возвращает ошибку завершения (nil — чистый выход).
func (p *Process) ExitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr
}

// Wait ждёт завершения и возвращает ошибку выхода.
func (p *Process) Wait() error {
	<-p.done
	return p.ExitErr()
}

// Stop аккуратно останавливает процесс: сигнал → ожидание grace → kill.
func (p *Process) Stop(grace time.Duration) error {
	if p.Cmd == nil || p.Cmd.Process == nil {
		return nil
	}
	if !p.Running() {
		return nil
	}
	if grace <= 0 {
		grace = 3 * time.Second
	}
	if err := terminate(p.Cmd.Process); err != nil {
		if kerr := p.Cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
			return kerr
		}
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(grace):
		if err := p.Cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		<-p.done
		return nil
	}
}

// Run выполняет программу и возвращает её stdout (для коротких вызовов: ffprobe, netsh, sdb).
func (s *Supervisor) Run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	path := name
	if !strings.ContainsAny(name, `/\`) {
		if p, err := LookPath(name + extFor(runtime.GOOS)); err == nil {
			path = p
		}
	}
	cmd := exec.CommandContext(ctx, path, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	setProcAttrs(cmd)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.Bytes(), fmt.Errorf("%s: %s", name, msg)
	}
	return stdout.Bytes(), nil
}

// LookPath ищет программу: сначала в bin/ рядом с orc, затем в PATH.
func LookPath(name string) (string, error) {
	// Рядом с рабочим каталогом (C:\tv\bin) — приоритет над PATH: там лежат наши версии.
	for _, dir := range []string{filepath.Join("bin", name), filepath.Join("..", "bin", name)} {
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			abs, aerr := filepath.Abs(dir)
			if aerr == nil {
				return abs, nil
			}
			return dir, nil
		}
	}
	return exec.LookPath(name)
}

func extFor(goos string) string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
