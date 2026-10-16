//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// installService регистрирует orc как службу Windows с автозапуском и перезапуском при сбое.
//
// Почему через PowerShell-скрипт, а не через golang.org/x/sys/windows/svc:
//   - тот же скрипт используется при ручной установке (docs/10), значит поведение одинаково;
//   - в скрипте уже описаны политика перезапуска (restart on failure) и права;
//   - мы не тянем вторую зависимость ради одной операции установки.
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
