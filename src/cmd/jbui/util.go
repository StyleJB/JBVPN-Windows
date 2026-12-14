//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

func lower(s string) string       { return strings.ToLower(s) }
func contains(s, sub string) bool { return strings.Contains(s, sub) }

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	return p
}

func exeDir() string {
	p := exePath()
	if p == "" {
		return "."
	}
	return filepath.Dir(p)
}

// findSingBox ищет ядро рядом с программой — так же, как основной клиент.
func findSingBox() string {
	for _, p := range []string{
		filepath.Join(exeDir(), "sing-box.exe"),
		filepath.Join(exeDir(), "core", "sing-box.exe"),
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// ---------- системный прокси ----------

const proxyAddr = "127.0.0.1:10808"

// findXray ищет транспорт Xray. В 1.10.x он лежит в core/ рядом с sing-box.
func findXray() string {
	for _, p := range []string{
		filepath.Join(exeDir(), "xray.exe"),
		filepath.Join(exeDir(), "core", "xray.exe"),
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

const (
	internetOptionPerUserOption = 1
	internetOptionRefresh       = 37
)

var (
	wininet       = syscall.NewLazyDLL("wininet.dll")
	procSetOption = wininet.NewProc("InternetSetOptionW")
)

func notifyProxyChanged() {
	_, _, _ = procSetOption.Call(0, internetOptionRefresh, 0, 0)
	_, _, _ = procSetOption.Call(0, internetOptionPerUserOption, 0, 0)
}

func setSystemProxy(on bool, server string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if on {
		if err := k.SetDWordValue("ProxyEnable", 1); err != nil {
			return err
		}
		if server == "" {
			server = proxyAddr
		}
		if err := k.SetStringValue("ProxyServer", server); err != nil {
			return err
		}
		if err := k.SetStringValue("ProxyOverride", "<local>"); err != nil {
			return err
		}
	} else {
		if err := k.SetDWordValue("ProxyEnable", 0); err != nil {
			return err
		}
		_ = k.DeleteValue("ProxyServer")
	}
	notifyProxyChanged()
	return nil
}

// setAutostart включает/выключает автозапуск.
//
// Основной путь — задача Планировщика "JBVPN Autostart" (RunLevel Highest),
// созданная установщиком: она стартует клиент с правами администратора без
// UAC. HKCU\Run оставлен только как совместимый fallback для старых установок.
func setAutostart(on bool) error {
	// Чистим старый HKCU\Run, чтобы не было двух автозапусков.
	if k, _, err := registry.CreateKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE|registry.QUERY_VALUE); err == nil {
		_ = k.DeleteValue("JBVPN")
		k.Close()
	}

	verb := "/ENABLE"
	if !on {
		verb = "/DISABLE"
	}
	out, err := exec.Command("schtasks", "/Change", "/TN", "JBVPN Autostart", verb).CombinedOutput()
	if err == nil {
		return nil
	}

	if on {
		// Задачи ещё нет (обновление со старой версии). Регистрируем оба
		// задания, если установщик положил скрипт рядом с exe.
		script := filepath.Join(exeDir(), "register-tasks.ps1")
		if _, statErr := os.Stat(script); statErr == nil {
			if out2, err2 := exec.Command("powershell", "-NoProfile", "-NonInteractive",
				"-ExecutionPolicy", "Bypass", "-File", script,
				"-ExePath", exePath()).CombinedOutput(); err2 == nil {
				return nil
			} else {
				out = out2
			}
		}
	}

	// Fallback: старый HKCU\Run. Работает без прав, но запускает UI без
	// elevation — Mixed/TUN в этом режиме потребуют UAC при подключении.
	k, _, kerr := registry.CreateKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE|registry.QUERY_VALUE)
	if kerr != nil {
		if len(out) > 0 {
			return kerr
		}
		return kerr
	}
	defer k.Close()
	if !on {
		_ = k.DeleteValue("JBVPN")
		return nil
	}
	exe := exePath()
	if exe == "" {
		return os.ErrNotExist
	}
	return k.SetStringValue("JBVPN", `"`+exe+`"`)
}

func autostartEnabled() bool {
	out, err := exec.Command("schtasks", "/Query", "/TN", "JBVPN Autostart", "/FO", "LIST").Output()
	if err == nil {
		s := string(out)
		return !strings.Contains(s, "Disabled") && !strings.Contains(s, "Отключено")
	}
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Run`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("JBVPN")
	return err == nil && strings.TrimSpace(v) != ""
}

// hideWindow не даёт консольному sing-box мигнуть чёрным окном.
func hideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
