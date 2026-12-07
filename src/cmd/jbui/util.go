//go:build windows

package main

import (
	"os"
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

// setAutostart включает/выключает запуск при входе в систему (HKCU\...\Run).
func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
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

// hideWindow не даёт консольному sing-box мигнуть чёрным окном.
func hideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
