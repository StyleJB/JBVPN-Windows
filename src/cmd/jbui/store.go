//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Сессия — тот же файл, что пишет основной клиент:
// %LOCALAPPDATA%\JBVPN\session.bin, зашифрованный DPAPI под текущего
// пользователя. Поэтому логин общий: вошёл в старом клиенте — новая оболочка
// уже авторизована, и наоборот.
type Session struct {
	Token string `json:"token"`
	Email string `json:"email"`
	Mode  string `json:"mode"`
	Node  string `json:"node,omitempty"`
}

type dataBlob struct {
	size uint32
	data *byte
}

var (
	crypt32DLL    = windows.NewLazySystemDLL("crypt32.dll")
	procProtect   = crypt32DLL.NewProc("CryptProtectData")
	procUnprotect = crypt32DLL.NewProc("CryptUnprotectData")
)

func protect(b []byte) ([]byte, error) {
	var in, out dataBlob
	if len(b) > 0 {
		in.size = uint32(len(b))
		in.data = &b[0]
	}
	r, _, err := procProtect.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.data)))
	res := make([]byte, out.size)
	copy(res, unsafe.Slice(out.data, out.size))
	return res, nil
}

func unprotect(b []byte) ([]byte, error) {
	var in, out dataBlob
	if len(b) > 0 {
		in.size = uint32(len(b))
		in.data = &b[0]
	}
	r, _, err := procUnprotect.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.data)))
	res := make([]byte, out.size)
	copy(res, unsafe.Slice(out.data, out.size))
	return res, nil
}

func appDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.Getenv("APPDATA")
	}
	if base == "" {
		base = "."
	}
	dir := filepath.Join(base, "JBVPN")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

func sessionPath() string  { return filepath.Join(appDir(), "session.bin") }
func keyPath() string      { return filepath.Join(appDir(), "key.bin") }
func settingsPath() string { return filepath.Join(appDir(), "ui-settings.json") }

func LoadSession() *Session {
	raw, err := os.ReadFile(sessionPath())
	if err != nil || len(raw) == 0 {
		return &Session{}
	}
	plain, err := unprotect(raw)
	if err != nil {
		return &Session{}
	}
	var s Session
	if json.Unmarshal(plain, &s) != nil {
		return &Session{}
	}
	return &s
}

// SaveSession пишет сессию, сохраняя выбранный узел и режим из прошлой записи
// (иначе вход из интерфейса сбрасывал бы выбор сервера).
func SaveSession(token, email string) error {
	prev := LoadSession()
	if prev.Node == "" {
		prev = &Session{}
	}
	s := &Session{Token: strings.TrimSpace(token), Email: strings.TrimSpace(email),
		Mode: prev.Mode, Node: prev.Node}
	if s.Token == "" {
		return os.Remove(sessionPath())
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	enc, err := protect(raw)
	if err != nil {
		return err
	}
	return os.WriteFile(sessionPath(), enc, 0o600)
}

// ClearSession забывает токен (выход из аккаунта в приложении).
func ClearSession() error {
	err := os.Remove(sessionPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ---------- ключ доступа (вход без аккаунта) ----------
//
// Человек, купивший ключ в кабинете или получивший ссылку vless://, может
// вставить её в приложение и пользоваться VPN без логина/пароля. Ссылка лежит
// в key.bin под DPAPI — файл бесполезен вне учётной записи Windows.

func LoadKeyLink() string {
	raw, err := os.ReadFile(keyPath())
	if err != nil || len(raw) == 0 {
		return ""
	}
	plain, err := unprotect(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(plain))
}

func SaveKeyLink(link string) error {
	link = strings.TrimSpace(link)
	if link == "" {
		return ClearKeyLink()
	}
	enc, err := protect([]byte(link))
	if err != nil {
		return err
	}
	return os.WriteFile(keyPath(), enc, 0o600)
}

func ClearKeyLink() error {
	err := os.Remove(keyPath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ---------- настройки оболочки ----------

func defaultSettings() map[string]any {
	return map[string]any{
		"autostart":     true,
		"autoconnect":   true,
		"killswitch":    true,
		"dns":           "1.1.1.1",
		"mtu":           1500,
		"lanAccess":     false,
		"bypassRu":      true,
		"splitMode":     "only",
		"tray":          true,
		"autoUpdate":    true,
		"smartwifi":     false,
		"schedule":      false,
		"scheduleStart": "09:00",
		"scheduleEnd":   "18:00",
		"language":      "ru",
		"theme":         "dark",
		"mode":          "mixed",
		"stack":         "system",
		"proto":         "auto",
		// Авто-режим: при запуске выбираем быстрейшую локацию, а при её
		// падении Xray сам переключает новые соединения на живую. Ручной
		// выбор узла выключает авто-режим до нажатия карточки «Авто».
		"autoServer":       true,
		"autoFailover":     true,
		"probeIntervalSec": 5,
		"probeTimeoutSec":  3,
		"switchAfterFails": 2,
		"node":             autoNodeID,
		// Выбранные приложения раздельного туннеля. Раньше список жил только
		// в памяти: после перезапуска клиента галочки пропадали, а правила в
		// ядро уходили пустыми — «Раздельный туннель» выглядел неработающим.
		"selectedApps": []any{},
	}
}

func loadSettings() map[string]any {
	out := defaultSettings()
	raw, err := os.ReadFile(settingsPath())
	if err != nil {
		return out
	}
	var saved map[string]any
	if json.Unmarshal(raw, &saved) != nil {
		return out
	}
	_, hadAuto := saved["autoServer"]
	for k, v := range saved {
		out[k] = v
	}
	// Миграция на авто-режим: в 1.11.27 и раньше настройки autoServer не было,
	// поэтому у всех существующих установок включаем выбор быстрейшей локации.
	// Ручной выбор узла сразу выставляет autoServer=false и больше не трогается.
	if !hadAuto {
		out["autoServer"] = true
		out["autoFailover"] = true
		out["node"] = autoNodeID
	}
	return out
}

func saveSettings(m map[string]any) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := settingsPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, settingsPath())
}

func fmtDate(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).Format("02.01.2006")
}

// countryOf достаёт страну и флаг из имени узла. Имена приходят как
// «Амстердам», «Нидерланды · Амстердам» и т.п. — ищем по словарю.
func countryOf(name string) (string, string) {
	table := []struct {
		keys          []string
		country, flag string
	}{
		{[]string{"амстердам", "нидерланд", "amsterdam", "netherlands"}, "Нидерланды", "🇳🇱"},
		{[]string{"хельсинки", "финлянд", "helsinki", "finland"}, "Финляндия", "🇫🇮"},
		{[]string{"франкфурт", "германи", "frankfurt", "germany"}, "Германия", "🇩🇪"},
		{[]string{"стамбул", "турци", "istanbul", "turkey"}, "Турция", "🇹🇷"},
		{[]string{"финикс", "сша", "phoenix", "usa", "united states"}, "США", "🇺🇸"},
		{[]string{"лондон", "британ", "london", "uk"}, "Великобритания", "🇬🇧"},
		{[]string{"варшав", "польш", "warsaw", "poland"}, "Польша", "🇵🇱"},
		{[]string{"прага", "чехи", "prague", "czech"}, "Чехия", "🇨🇿"},
		{[]string{"сингапур", "singapore"}, "Сингапур", "🇸🇬"},
		{[]string{"токио", "япони", "tokyo", "japan"}, "Япония", "🇯🇵"},
	}
	low := lower(name)
	for _, row := range table {
		for _, k := range row.keys {
			if contains(low, k) {
				return row.country, row.flag
			}
		}
	}
	return name, "🌐"
}
