// Package net реализует сетевой контур orc: диагностику LAN/прокси,
// состояние доставки для ТВ, внутренний kill-switch и правила маршрутизации
// без какого-либо изменения системных параметров маршрутизации ОС (docs/09, docs/13).
package net

import (
	"strings"
	"sync"
	"time"
)

const (
	// KillSwitchNormal — штатный режим контура.
	KillSwitchNormal = "normal"
	// KillSwitchTripped — аварийный режим при отказе ядра или ручном срабатывании.
	KillSwitchTripped = "tripped"

	// ActionStopServices останавливает внутренние потоковые/DNS-ответы orc для внешних адресов.
	ActionStopServices = "stop-services"
	// ActionBlockAll блокирует выдачу маршрутизируемых ответов внутри контура orc.
	ActionBlockAll = "block-all"
)

// KillSwitchStatus — снимок состояния kill-switch для /api/v1/health и /api/v1/net/status.
type KillSwitchStatus struct {
	Enabled   bool   `json:"enabled"`
	State     string `json:"state"`               // normal | tripped
	Action    string `json:"action"`              // stop-services | block-all
	Reason    string `json:"reason,omitempty"`    // причина срабатывания
	TrippedAt string `json:"trippedAt,omitempty"` // RFC3339
}

// KillSwitch управляет аварийной блокировкой на уровне самого сервиса orc,
// никогда не затрагивая параметры маршрутизации Windows или сетевых адаптеров.
type KillSwitch struct {
	mu        sync.RWMutex
	enabled   bool
	action    string
	state     string
	reason    string
	trippedAt time.Time
	onTrip    func(action, reason string)
	onReset   func()
}

// NewKillSwitch создаёт внутренний kill-switch с безопасным действием по умолчанию.
func NewKillSwitch(enabled bool, action string) *KillSwitch {
	ks := &KillSwitch{state: KillSwitchNormal}
	ks.Configure(enabled, action)
	return ks
}

// Configure обновляет настройки kill-switch из живого конфига.
func (k *KillSwitch) Configure(enabled bool, action string) {
	act := normalizeKillAction(action)
	k.mu.Lock()
	k.enabled = enabled
	k.action = act
	if !enabled && k.state == KillSwitchTripped {
		k.state = KillSwitchNormal
		k.reason = ""
		k.trippedAt = time.Time{}
	}
	k.mu.Unlock()
}

// SetCallbacks регистрирует внутренние обработчики срабатывания и сброса
// (например, остановку активных HLS-сессий и запись события в БД).
func (k *KillSwitch) SetCallbacks(onTrip func(action, reason string), onReset func()) {
	k.mu.Lock()
	k.onTrip = onTrip
	k.onReset = onReset
	k.mu.Unlock()
}

// Trip переводит включённый kill-switch в состояние tripped.
// Возвращает true, если произошёл переход normal -> tripped.
func (k *KillSwitch) Trip(reason string) bool {
	msg := strings.TrimSpace(reason)
	if msg == "" {
		msg = "отказ сетевого контура"
	}
	k.mu.Lock()
	if !k.enabled {
		k.mu.Unlock()
		return false
	}
	already := k.state == KillSwitchTripped
	k.state = KillSwitchTripped
	k.reason = msg
	if !already {
		k.trippedAt = time.Now().UTC()
	}
	act := k.action
	cb := k.onTrip
	k.mu.Unlock()

	if !already && cb != nil {
		cb(act, msg)
	}
	return !already
}

// Reset возвращает kill-switch в штатный режим normal.
// Возвращает true, если до вызова он был в состоянии tripped.
func (k *KillSwitch) Reset() bool {
	k.mu.Lock()
	wasTripped := k.state == KillSwitchTripped
	k.state = KillSwitchNormal
	k.reason = ""
	k.trippedAt = time.Time{}
	cb := k.onReset
	k.mu.Unlock()

	if wasTripped && cb != nil {
		cb()
	}
	return wasTripped
}

// IsTripped сообщает, находится ли kill-switch в аварийном состоянии.
func (k *KillSwitch) IsTripped() bool {
	if k == nil {
		return false
	}
	k.mu.RLock()
	tripped := k.enabled && k.state == KillSwitchTripped
	k.mu.RUnlock()
	return tripped
}

// Snapshot возвращает потокобезопасную копию состояния kill-switch.
func (k *KillSwitch) Snapshot() KillSwitchStatus {
	if k == nil {
		return KillSwitchStatus{State: KillSwitchNormal, Action: ActionStopServices}
	}
	k.mu.RLock()
	st := KillSwitchStatus{
		Enabled: k.enabled,
		State:   k.state,
		Action:  k.action,
		Reason:  k.reason,
	}
	if !k.trippedAt.IsZero() {
		st.TrippedAt = k.trippedAt.Format(time.RFC3339)
	}
	k.mu.RUnlock()
	return st
}

func normalizeKillAction(action string) string {
	switch strings.TrimSpace(action) {
	case ActionBlockAll:
		return ActionBlockAll
	default:
		return ActionStopServices
	}
}
