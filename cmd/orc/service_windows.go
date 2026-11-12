//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// installService регистрирует автозапуск orc в Планировщике заданий Windows (Register-ScheduledTask, SYSTEM, AtStartup)
// и сетевые правила через tools/install-services.ps1 (#09).
//
// Почему Планировщик заданий через PowerShell-скрипт, а не sc.exe или golang.org/x/sys/windows/svc:
//   - обычный CLI-бинарник без StartServiceCtrlDispatcher в sc.exe падает по таймауту SCM с ошибкой 1053;
//   - тот же скрипт используется при ручной установке (docs/10) и для TorrServer, значит поведение одинаково;
//   - мы не тянем внешние зависимости ради одной операции установки.
func installService() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	script := filepath.Join(filepath.Dir(exe), "..", "tools", "install-services.ps1")
	script, _ = filepath.Abs(script)
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("не найден %s (ожидается рядом с orc.exe в C:\\tv\\bin)", script)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass",
		"-File", script, "-OrcPath", exe)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
