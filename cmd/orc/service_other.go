//go:build !windows

package main

import "errors"

// installService на не-Windows-платформах не поддерживается:
// прод разворачивается на Windows-ПК заказчика (docs/05 §2), Linux/macOS — только для разработки.
func installService() error {
	return errors.New("регистрация автозапуска поддерживается только на Windows (см. tools/install-services.ps1)")
}
