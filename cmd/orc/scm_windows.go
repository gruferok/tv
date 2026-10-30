//go:build windows

package main

// Минимальная поддержка Windows SCM — без внешних зависимостей.
//
// Служба создаётся tools/install-services.ps1 через sc.exe, поэтому её запускает
// диспетчер служб Windows (SCM). SCM ждёт от процесса вызова
// StartServiceCtrlDispatcherW; без него через 30 секунд приходит ошибка 1053
// («служба не ответила на запрос запуска»), служба помечается как упавшая, а
// политика восстановления (sc.exe failure … restart/5000) запускает её снова —
// второй экземпляр не может занять порты и тоже падает. Получается цикл
// перезапусков, а `sc query` показывает службу как остановленную.
//
// Зависимость golang.org/x/sys/windows/svc запрещена (AGENTS.md §1), поэтому
// протокол SCM реализован напрямую через syscall (стандартная библиотека).
//
// Протокол: https://learn.microsoft.com/windows/win32/services/service-service-control-manager

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// SERVICE_WIN32_OWN_PROCESS — служба работает в собственном процессе.
	scmServiceWin32OwnProcess = 0x00000010

	scmServiceStopped      = 1
	scmServiceStartPending = 2
	scmServiceStopPending  = 3
	scmServiceRunning      = 4

	scmServiceAcceptStop     = 0x00000001
	scmServiceAcceptShutdown = 0x00000002

	scmControlStop     = 0x00000001
	scmControlShutdown = 0x00000005

	// ERROR_FAILED_SERVICE_CONTROLLER_CONNECT — нас запустили не через SCM.
	scmErrorNotController = 1063
)

// scmStatus — SERVICE_STATUS (Win32).
type scmStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

// scmTableEntry — SERVICE_TABLE_ENTRYW (Win32).
type scmTableEntry struct {
	ServiceName *uint16
	ServiceProc uintptr
}

var (
	advapi32                       = syscall.NewLazyDLL("advapi32.dll")
	procStartServiceCtrlDispatcher = advapi32.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlHandler = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus           = advapi32.NewProc("SetServiceStatus")
)

// scmServiceName — имя службы в SCM (её создаёт install-services.ps1).
const scmServiceName = "orc"

// scmTable держится в переменной пакета: SCM читает таблицу синхронно, а
// сборщик мусора не должен унести её.
var scmTable []scmTableEntry

// scmListen подключает процесс к диспетчеру служб Windows.
//
// Вызывается в отдельной горутине: StartServiceCtrlDispatcherW блокируется до
// остановки службы. Если процесс запущен как служба — SCM вызывает наше тело
// службы, и оно отчитывается о состоянии:
//
//	SERVICE_START_PENDING → (сервер поднят) → SERVICE_RUNNING
//	→ (SCM прислал STOP/SHUTDOWN) → тело завершилось → SERVICE_STOPPED.
//
// Если процесс запустили обычно (из консоли), диспетчер отвечает ошибкой
// 1063 (ERROR_FAILED_SERVICE_CONTROLLER_CONNECT) — тогда ничего не меняется.
//
// stop закрывается, когда SCM прислал SERVICE_CONTROL_STOP/SHUTDOWN;
// ready — когда сервер поднялся; finished — когда тело службы завершилось.
func scmListen(stop chan struct{}, ready chan struct{}, finished chan struct{}) {
	var (
		stopOnce sync.Once
		statusMu sync.Mutex
		status   scmStatus
		handle   uintptr
	)

	setStatus := func(state uint32, accepted uint32) {
		statusMu.Lock()
		defer statusMu.Unlock()
		status.ServiceType = scmServiceWin32OwnProcess
		status.CurrentState = state
		status.ControlsAccepted = accepted
		status.Win32ExitCode = 0
		status.CheckPoint = 0
		status.WaitHint = 0
		if handle == 0 {
			return
		}
		procSetServiceStatus.Call(handle, uintptr(unsafe.Pointer(&status)))
	}

	handler := syscall.NewCallback(func(control uintptr, eventType uintptr, eventData uintptr, context uintptr) uintptr {
		switch uint32(control) {
		case scmControlStop, scmControlShutdown:
			setStatus(scmServiceStopPending, 0)
			stopOnce.Do(func() { close(stop) })
		}
		return 0
	})

	body := syscall.NewCallback(func(serviceType uintptr, arg uintptr) uintptr {
		// Обработчик управления: без него SCM не сможет остановить службу
		// (sc stop), и канал stop не закроется.
		h, _, err := procRegisterServiceCtrlHandler.Call(0, handler, 0, 0)
		if h == 0 {
			fmt.Fprintf(os.Stderr, "не удалось зарегистрировать обработчик SCM: %v\n", err)
			return 1
		}
		statusMu.Lock()
		handle = h
		statusMu.Unlock()
		setStatus(scmServiceStartPending, 0)

		<-ready // сервер поднялся
		setStatus(scmServiceRunning, scmServiceAcceptStop|scmServiceAcceptShutdown)

		<-stop     // SCM попросил остановиться
		<-finished // тело службы завершило работу
		setStatus(scmServiceStopped, 0)
		return 0
	})

	name, err := syscall.UTF16PtrFromString(scmServiceName)
	if err != nil {
		return
	}
	scmTable = []scmTableEntry{{ServiceName: name, ServiceProc: body}}

	ret, _, err := procStartServiceCtrlDispatcher.Call(uintptr(unsafe.Pointer(&scmTable[0])))
	if ret == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == scmErrorNotController {
			// Нас запустили не через SCM (обычный запуск из консоли).
			return
		}
		fmt.Fprintf(os.Stderr, "диспетчер служб Windows не принял процесс: %v\n", err)
		return
	}
	// Служба остановилась: диспетчер вернул управление.
}
