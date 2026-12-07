package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	k32             = windows.NewLazySystemDLL("kernel32.dll")
	procCreateMutex = k32.NewProc("CreateMutexW")
	procSetLastErr  = k32.NewProc("SetLastError")
	procGetLastErr  = k32.NewProc("GetLastError")
	procCreateDirW  = k32.NewProc("CreateDirectoryW")
)

func errno() uintptr {
	r, _, _ := procGetLastErr.Call()
	return r
}

func mkMutex(name string) (windows.Handle, uintptr) {
	n, _ := windows.UTF16PtrFromString(name)
	h, _, e1 := procCreateMutex.Call(0, 0, uintptr(unsafe.Pointer(n)))
	return windows.Handle(h), uintptr(e1.(syscall.Errno))
}

func main() {
	d, _ := os.MkdirTemp("", "probe")
	dn, _ := windows.UTF16PtrFromString(d)
	// 1) создаём уже существующую папку — CreateDirectoryW ставит ERROR_ALREADY_EXISTS (183)
	r, _, e := procCreateDirW.Call(uintptr(unsafe.Pointer(dn)), 0)
	fmt.Printf("CreateDirectory(existing): r=%d err=%d lastError=%d\n", r, uintptr(e.(syscall.Errno)), errno())

	// 2) новый мьютекс БЕЗ сброса last error — как в текущем коде
	h, e1 := mkMutex(`Local\JBVPN.Probe.Unique.A`)
	fmt.Printf("СБРОСА НЕТ:  handle!=0=%v e1=%d => «уже существует»=%v (должно быть false)\n", h != 0, e1, e1 == 183)
	windows.CloseHandle(h)

	// 3) тот же вызов, но со сбросом last error — как будет после фикса
	procSetLastErr.Call(0)
	h, e1 = mkMutex(`Local\JBVPN.Probe.Unique.B`)
	fmt.Printf("СБРОС ЕСТЬ:  handle!=0=%v e1=%d => «уже существует»=%v (должно быть false)\n", h != 0, e1, e1 == 183)
	windows.CloseHandle(h)

	// 4) и теперь реально существующий мьютекс
	procSetLastErr.Call(0)
	h1, e1 := mkMutex(`Local\JBVPN.Probe.Real`)
	fmt.Printf("первый:      e1=%d exists=%v\n", e1, e1 == 183)
	procSetLastErr.Call(0)
	h2, e2 := mkMutex(`Local\JBVPN.Probe.Real`)
	fmt.Printf("второй:      e2=%d exists=%v (должно быть true)\n", e2, e2 == 183)
	windows.CloseHandle(h1)
	windows.CloseHandle(h2)
	_ = syscall.Getpid()
	os.RemoveAll(d)
}
