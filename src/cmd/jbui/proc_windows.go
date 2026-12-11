//go:build windows

package main

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processAlive проверяет процесс по имени через Toolhelp32. Штатный tasklist
// на машинах с застрявшим сетевым фильтром/антивирусом может висеть десятки
// секунд; в критическом пути подключения это недопустимо.
// При ошибке API считаем процесс живым — лучше попросить перезагрузку, чем
// запускать второе ядро поверх неизвестного состояния.
func processAlive(name string) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return true
	}
	want := strings.ToLower(strings.TrimSpace(name))
	for {
		if strings.ToLower(windows.UTF16ToString(entry.ExeFile[:])) == want {
			return true
		}
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}
	return false
}
