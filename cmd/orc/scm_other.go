//go:build !windows

package main

// scmListen — заглушка для не-Windows систем: диспетчер служб есть только
// в Windows, поэтому каналы просто не используются (обычный запуск и
// остановка по сигналу). Сигнатура совпадает с windows-версией.
func scmListen(stop chan struct{}, ready chan struct{}, finished chan struct{}) {}
