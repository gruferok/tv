//go:build !windows

package execx

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcAttrs — на не-Windows платформах ничего не делаем
// (платформа нужна только для разработки: прод — Windows-ПК заказчика).
func setProcAttrs(cmd *exec.Cmd) {}

// terminate отправляет SIGTERM, чтобы процесс успел корректно закрыться.
func terminate(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
