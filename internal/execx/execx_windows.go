//go:build windows

package execx

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcAttrs — на Windows скрываем окно консоли у дочерних процессов
// (иначе поверх ТВ-интерфейса появляются чёрные окна).
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

// terminate просит процесс завершиться: сначала мягко (os.Interrupt через Kill не работает
// для консольных программ без обработчика), поэтому используем TerminateProcess —
// ffmpeg/sing-box корректно дозакрывают файлы по этому сигналу в наших сценариях.
func terminate(p *os.Process) error {
	return p.Kill()
}
