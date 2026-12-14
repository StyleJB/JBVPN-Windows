//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// Права администратора.
//
// TUN-режим создаёт сетевой адаптер и меняет таблицу маршрутов — Windows
// разрешает это только elevated-процессу. Установщик JB VPN запускается от
// администратора, но сама программа — нет (иначе каждый запуск просил бы UAC
// даже тем, кто пользуется только режимом «Прокси»).
//
// Поэтому повышаем права по требованию: пользователь нажимает «Подключить» в
// TUN/Mixed, программа показывает стандартный запрос UAC и перезапускается уже
// с правами, сразу подключаясь (флаг --connect).

var (
	shell32            = syscall.NewLazyDLL("shell32.dll")
	procShellExecute   = shell32.NewProc("ShellExecuteW")
	advapi32           = syscall.NewLazyDLL("advapi32.dll")
	procOpenToken      = advapi32.NewProc("OpenProcessToken")
	procTokenElevation = advapi32.NewProc("GetTokenInformation")
)

// isAdmin — запущен ли процесс с повышенными правами.
func isAdmin() bool {
	h, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer h.Close()
	var elevated uint32
	var ret uint32
	r, _, _ := procTokenElevation.Call(
		uintptr(h),
		20, // TokenElevation
		uintptr(unsafe.Pointer(&elevated)),
		uintptr(unsafe.Sizeof(elevated)),
		uintptr(unsafe.Pointer(&ret)),
	)
	_ = r
	return elevated != 0
}

// elevate перезапускает программу с правами администратора и открытым сразу
// подключением. Возвращает ошибку, если пользователь отклонил UAC.
func elevate(extraArgs string) error {
	exe := exePath()
	if exe == "" {
		return fmt.Errorf("не удалось определить путь программы")
	}
	args := extraArgs
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	var argPtr *uint16
	if args != "" {
		argPtr, _ = syscall.UTF16PtrFromString(args)
	}
	dir, _ := syscall.UTF16PtrFromString(exeDir())
	r, _, _ := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(argPtr)),
		uintptr(unsafe.Pointer(dir)),
		1, // SW_SHOWNORMAL
	)
	// ShellExecute возвращает код > 32 при успехе; 1223 — отказ в UAC.
	if r <= 32 {
		if r == 1223 || r == 5 {
			return fmt.Errorf("запрос прав администратора отклонён")
		}
		return fmt.Errorf("не удалось перезапустить с правами администратора (код %d)", r)
	}
	return nil
}

// openPath показывает папку или файл в проводнике от имени пользователя.
// explorer.exe, запущенный из elevated-процесса, открывает окно от
// администратора и не видит диск пользователя — поэтому путь передаём через
// ShellExecute, он поднимает уже существующий explorer.
func openPath(path string) error {
	// Ссылки (личный кабинет, сайт) — это не файлы: os.Stat на URL всегда
	// возвращает ошибку, из-за чего кнопка «Личный кабинет» не работала.
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return shellOpen(path)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("путь не найден: %v", err)
	}
	return shellOpen(path)
}

func shellOpen(path string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(path)
	r, _, _ := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0, 0, 1,
	)
	if r <= 32 {
		return fmt.Errorf("проводник не открылся (код %d)", r)
	}
	return nil
}
