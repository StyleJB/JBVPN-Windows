package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"unsafe"

	"jbvpn/win/internal/core"

	"golang.org/x/sys/windows"
)

// Сессия хранится в %LOCALAPPDATA%\JBVPN\session.bin и шифруется DPAPI
// (CryptProtectData) — расшифровать может только тот же пользователь на этой машине.
type Session struct {
	Token string `json:"token"`
	Email string `json:"email"`
	Mode  string `json:"mode"`
	// Node — выбранный узел (id сервера); пусто — Smart Node.
	Node string `json:"node,omitempty"`
	// Split — настройки раздельного туннелирования по приложениям.
	Split *core.SplitConfig `json:"split,omitempty"`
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

func sessionPath() string { return filepath.Join(appDir(), "session.bin") }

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

func SaveSession(s *Session) error {
	plain, err := json.Marshal(s)
	if err != nil {
		return err
	}
	enc, err := protect(plain)
	if err != nil {
		return err
	}
	tmp := sessionPath() + ".tmp"
	if err := os.WriteFile(tmp, enc, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, sessionPath())
}

func ClearSession() {
	_ = os.Remove(sessionPath())
}
