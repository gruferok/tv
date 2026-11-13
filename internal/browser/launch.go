package browser

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
)

// ProcessHandle — управляемый процесс фонового браузера.
type ProcessHandle interface {
	Running() bool
	Done() <-chan struct{}
	ExitErr() error
	Stop(grace time.Duration) error
}

// ProcessStarter запускает дочерний процесс браузера (в проде — адаптер над *execx.Supervisor).
type ProcessStarter interface {
	Start(ctx context.Context, cmd execx.Cmd) (ProcessHandle, error)
}

type supervisorStarter struct {
	sup *execx.Supervisor
}

// NewSupervisorStarter оборачивает *execx.Supervisor в ProcessStarter.
func NewSupervisorStarter(sup *execx.Supervisor) ProcessStarter {
	if sup == nil {
		return nil
	}
	return &supervisorStarter{sup: sup}
}

func (s *supervisorStarter) Start(ctx context.Context, cmd execx.Cmd) (ProcessHandle, error) {
	return s.sup.Start(ctx, cmd)
}

// WatchdogBackoff вычисляет задержку перезапуска упавшего браузера: 1 → 2 → 4 → 8 → 16 → 20 с (docs/14 P-10, P-30).
func WatchdogBackoff(attempt int) time.Duration {
	return BackoffWithCap(attempt, time.Second, 20*time.Second)
}

// BackoffWithCap вычисляет экспоненциальную паузу base × 2^attempt с потолком capDelay.
func BackoffWithCap(attempt int, base, capDelay time.Duration) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if capDelay < base {
		capDelay = base
	}
	if attempt <= 0 {
		return base
	}
	if attempt > 16 {
		return capDelay
	}
	d := base << attempt
	if d <= 0 || d > capDelay {
		return capDelay
	}
	return d
}

// HealthSnapshot описывает состояние фонового браузера для GET /api/v1/health (P-30).
type HealthSnapshot struct {
	State         string    `json:"state"` // ok | degraded | down
	Reason        string    `json:"reason,omitempty"`
	Running       bool      `json:"running"`
	Tabs          int       `json:"tabs"`
	Restarts      int       `json:"restarts"`
	LastRestartAt time.Time `json:"lastRestartAt,omitempty"`
}

// FindBinary находит исполняемый файл Chrome/Edge на диске или в PATH.
// Пустое значение configured включает автопоиск по стандартным путям ОС.
func FindBinary(configured string) (string, error) {
	if p := strings.TrimSpace(configured); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
		if found, err := exec.LookPath(p); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("%w: указанный файл %q не найден", ErrNoBrowser, p)
	}

	var candidates []string
	if runtime.GOOS == "windows" {
		roots := []string{
			os.Getenv("ProgramFiles"),
			os.Getenv("ProgramFiles(x86)"),
			os.Getenv("LocalAppData"),
		}
		rels := []string{
			filepath.Join("Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join("Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join("Chromium", "Application", "chrome.exe"),
		}
		for _, r := range roots {
			if strings.TrimSpace(r) == "" {
				continue
			}
			for _, rel := range rels {
				candidates = append(candidates, filepath.Join(r, rel))
			}
		}
		for _, binName := range []string{"chrome.exe", "msedge.exe"} {
			if found, err := exec.LookPath(binName); err == nil {
				candidates = append(candidates, found)
			}
		}
	} else {
		for _, binName := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if found, err := exec.LookPath(binName); err == nil {
				candidates = append(candidates, found)
			}
		}
	}

	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", ErrNoBrowser
}

// BuildChromeArgs формирует флаги запуска Chrome/Edge:
//   - отладка CDP строго на 127.0.0.1:<remoteDebugPort>;
//   - в user-session с offscreen=true окно уводится за пределы экранов (--window-position=-3000,0);
//   - в headless включается --headless=new;
//   - звук страницы заглушается (--mute-audio);
//   - для загрузки расширений через CDP включается --enable-unsafe-extension-debugging.
func BuildChromeArgs(b config.Browser, profileDir string, extDirs []string) ([]string, []string) {
	var warnings []string
	w := b.WindowW
	if w <= 0 {
		w = 1920
	}
	h := b.WindowH
	if h <= 0 {
		h = 1080
	}

	args := []string{
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=" + strconv.Itoa(b.RemoteDebugPort),
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--autoplay-policy=no-user-gesture-required",
		"--enable-unsafe-extension-debugging",
		fmt.Sprintf("--window-size=%d,%d", w, h),
	}

	if b.LaunchMode == "headless" {
		args = append(args, "--headless=new")
	} else if b.Offscreen {
		x := b.WindowX
		if x > -1000 && x < 1000 {
			x = -3000
		}
		args = append(args, fmt.Sprintf("--window-position=%d,%d", x, b.WindowY))
	}

	if b.MuteAudio {
		args = append(args, "--mute-audio")
	}
	if !b.HWAccel {
		args = append(args, "--disable-gpu")
	}
	if len(extDirs) > 0 {
		joined := strings.Join(extDirs, ",")
		// На Chromium / Chrome for Testing эти флаги работают напрямую, а на branded-сборках
		// Chrome 137+ они игнорируются — поэтому orc дополнительно грузит MV3 через CDP
		// Extensions.loadUnpacked и предупреждает пользователя (docs/12 §7).
		args = append(args,
			"--disable-extensions-except="+joined,
			"--load-extension="+joined,
		)
		warnings = append(warnings, Chrome137ExtensionWarning)
	}
	args = append(args, "about:blank")
	return args, warnings
}
