//go:build windows

// JBVPN-Launch — тонкий запускатор без UAC.
//
// Запускает задачу Планировщика "JBVPN" (RunLevel Highest), которая стартует
// JBVPN.exe уже с правами администратора. Пользователь не видит UAC: задача
// создана установщиком один раз.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const taskName = "JBVPN"

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd
}

func main() {
	out, err := hidden(exec.Command("schtasks", "/Run", "/TN", taskName)).CombinedOutput()
	if err == nil {
		return
	}
	low := strings.ToLower(string(out))
	// Повторный запуск при уже работающем клиенте — не ошибка и не повод
	// поднимать второй процесс с UAC.
	if strings.Contains(low, "already running") || strings.Contains(low, "уже запущена") {
		return
	}
	// Задача отсутствует (старая установка/ручной запуск) — пробуем обычный
	// запуск. Это единственный путь, где Windows может показать UAC.
	exe, e := os.Executable()
	if e != nil {
		return
	}
	app := filepath.Join(filepath.Dir(exe), "JBVPN.exe")
	_ = hidden(exec.Command(app)).Start()
}
