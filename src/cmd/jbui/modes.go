//go:build windows

package main

import (
	"fmt"
	"strings"
)

// Режимы работы: переключение и то, как настройки интерфейса превращаются в
// параметры ядра.

func normMode(v string) string {
	switch strings.ToLower(v) {
	case modeTUN:
		return modeTUN
	case modeProxy:
		return modeProxy
	default:
		return modeMixed
	}
}

// GetMode отдаёт текущий режим и то, что о нём стоит знать интерфейсу.
func (a *App) GetMode() map[string]any {
	a.mu.Lock()
	cur := normMode(str(a.settings["mode"]))
	active := a.state.Mode
	admin := isAdmin()
	a.mu.Unlock()
	return map[string]any{
		"mode":        cur,
		"active":      active,
		"admin":       admin,
		"mixedIsDflt": true,
	}
}

// SetMode переключает режим. Если туннель уже поднят — переподключаемся, иначе
// пользователь нажал «TUN», а трафик продолжал идти по-старому.
func (a *App) SetMode(mode string) error {
	m := normMode(mode)
	if m != modeProxy && !isAdmin() {
		// Права поднимет Connect (он вернёт errNeedAdmin и предложит UAC);
		// здесь просто запоминаем выбор, чтобы после перезапуска он ожил.
		if err := a.SetSetting("mode", m); err != nil {
			return err
		}
		return errNeedAdmin
	}
	if err := a.SetSetting("mode", m); err != nil {
		return err
	}
	a.mu.Lock()
	wasConnected := a.state.Connected
	a.state.Mode = ""
	a.mu.Unlock()
	a.pushState()
	if wasConnected {
		if err := a.Disconnect(); err != nil {
			return err
		}
		return a.Connect()
	}
	return nil
}

// dnsKey переводит адрес DNS из настроек в ключ DNSOptions ядра.
func dnsKey(v string) string {
	v = strings.TrimSpace(strings.ToLower(v))
	switch v {
	case "", "auto":
		return ""
	case "1.1.1.1", "1.0.0.1", "cloudflare", "cf":
		return "cloudflare"
	case "8.8.8.8", "8.8.4.4", "google":
		return "google"
	case "9.9.9.9", "quad9":
		return "quad9"
	case "77.88.8.8", "77.88.8.1", "yandex", "яндекс":
		return "yandex"
	}
	return ""
}

// connectOptsLocked собирает параметры запуска из настроек и выбранных
// приложений. Вызывать под a.mu.
func (a *App) connectOptsLocked() engOpts {
	mtu := 1500
	switch v := a.settings["mtu"].(type) {
	case float64:
		mtu = int(v)
	case int:
		mtu = v
	}
	dns, _ := a.settings["dns"].(string)
	kill, _ := a.settings["killswitch"].(bool)
	lan, _ := a.settings["lanAccess"].(bool)
	bypass, _ := a.settings["bypassRu"].(bool)
	return engOpts{
		Mode:       normMode(str(a.settings["mode"])),
		SplitMode:  a.splitModeLocked(),
		Exes:       a.selectedAppsLocked(),
		KillSwitch: kill,
		LanAccess:  lan,
		BypassRu:   bypass,
		MTU:        mtu,
		DNS:        dnsKey(dns),
		Stack:      str(a.settings["stack"]),
		// Интервал проверки узлов в авто-режиме. 10 с — компромисс: быстро
		// замечаем упавший узел, но не гоняем лишний трафик.
		ProbeInterval: int(settingNum(a.settings["probeIntervalSec"])),
		ProbeTimeout:  int(settingNum(a.settings["probeTimeoutSec"])),
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// ModeLabel — человеческое название режима для строки состояния.
func ModeLabel(m string) string {
	switch normMode(m) {
	case modeProxy:
		return "Прокси"
	case modeTUN:
		return "TUN"
	default:
		return "Mixed"
	}
}

var _ = fmt.Sprintf
