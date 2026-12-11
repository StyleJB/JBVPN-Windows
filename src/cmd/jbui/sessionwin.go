//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

const sessionApp = "jbvpn-win"

// deviceFP — тот же стабильный отпечаток ПК, что понимает /device/auto.
// MachineGuid переживает переустановку клиента; наружу уходит только хэш.
func deviceFP() string {
	sum := sha256.Sum256([]byte("jbvpn-win|" + sessionHWID()))
	return "win-" + hex.EncodeToString(sum[:16])
}

// sessionHWID — стабильный идентификатор компьютера. MachineGuid переживает
// перезапуски и обновления клиента; если ключ реестра недоступен, берём имя
// машины и пользователя — этого достаточно, чтобы отличить два ПК.
func sessionHWID() string {
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE); err == nil {
		defer k.Close()
		if v, _, err := k.GetStringValue("MachineGuid"); err == nil {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	h, _ := os.Hostname()
	return strings.TrimSpace(h) + "|" + strings.TrimSpace(os.Getenv("USERNAME"))
}

// cancelSession останавливает heartbeat, не освобождая ключ: используется при
// переподключении на другой узел, где тот же HWID просто обновит lease.
func (a *App) cancelSession() (string, *Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionCancel != nil {
		a.sessionCancel()
		a.sessionCancel = nil
	}
	uuid := a.sessionUUID
	a.sessionUUID = ""
	return uuid, a.session
}

// stopSession останавливает heartbeat и освобождает ключ (выход/отключение).
func (a *App) stopSession() {
	uuid, sess := a.cancelSession()
	if uuid == "" || sess == nil || strings.TrimSpace(sess.Token) == "" {
		return
	}
	go func() {
		_ = NewAPI().WithToken(sess.Token).SessionRelease(uuid, sessionHWID(), sessionApp)
	}()
}

func (a *App) sessionConflict() {
	msg := "Нет свободного слота для устройства. Отвяжите любое устройство " +
		"в личном кабинете → «Устройства» и подключитесь снова. " +
		"Если не помогает — откройте «Диагностика» и отправьте отчёт в поддержку."
	a.mu.Lock()
	a.state.LastError = msg
	a.mu.Unlock()
	a.pushState()
	go func() { _ = a.Disconnect() }()
}

// startSession занимает ключ и держит lease, пока туннель подключён.
// В режиме логирования сервер возвращает busy=true и не блокирует; при
// включённой блокировке session_busy останавливает туннель с понятной ошибкой.
func (a *App) startSession(uuid, node, proto string) {
	a.cancelSession()
	uuid = strings.TrimSpace(uuid)
	if uuid == "" {
		return
	}
	a.mu.Lock()
	sess := a.session
	if sess == nil || strings.TrimSpace(sess.Token) == "" {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.sessionCancel = cancel
	a.sessionUUID = uuid
	a.mu.Unlock()

	go func() {
		api := NewAPI().WithToken(sess.Token)
		hwid := sessionHWID()
		busy, enforced, err := api.SessionClaim(uuid, hwid, sessionApp, node, proto)
		if err != nil {
			if ae, ok := err.(*apiError); ok && ae.Code == "session_busy" {
				a.sessionConflict()
				return
			}
			a.engine.note("сессия: " + err.Error())
		} else if busy && enforced {
			a.sessionConflict()
			return
		} else if busy {
			a.engine.note("сессия: ключ уже активен (режим логирования)")
		}

		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.mu.Lock()
				on := a.state.Connected
				a.mu.Unlock()
				if !on {
					return
				}
				busy, enforced, err := api.SessionHeartbeat(uuid, hwid, sessionApp, node, proto)
				if err != nil {
					if ae, ok := err.(*apiError); ok && ae.Code == "session_busy" {
						a.sessionConflict()
						return
					}
					continue
				}
				if busy && enforced {
					a.sessionConflict()
					return
				}
			}
		}
	}()
}
