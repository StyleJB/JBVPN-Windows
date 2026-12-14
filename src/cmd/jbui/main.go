//go:build windows

// JB VPN — оболочка на Wails/WebView2.
//
// Бэкенд переиспользует существующий код клиента (internal/core: разбор
// VLESS-ссылки и сборка конфига sing-box, DPAPI-сессию из %LOCALAPPDATA%)
// и говорит с интерфейсом через bindings.
package main

import (
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

// instanceID — ключ single-instance: обычный запуск и elevated --connect
// не должны блокировать друг друга.
func instanceID(admin bool) string {
	if admin {
		return "jbvpn-wails-1-admin"
	}
	return "jbvpn-wails-1"
}

func main() {
	// --selftest проверяет бэкенд без окна: удобно гонять под wine в CI.
	// --connect — перезапуск с правами администратора (UAC): окно открывается
	// и сразу поднимает туннель в выбранном режиме.
	autoconnect := false
	for _, a := range os.Args[1:] {
		switch a {
		case "--selftest":
			runSelfTest()
			return
		case "--netcheck":
			// Диагностика: показать, что клиент видит смену сети. Регистрируемся
			// с начальным уведомлением — так проверяется и сам колбэк.
			stop := startNetNotifications(true)
			fmt.Println("netsig:", netSignature())
			deadline := time.After(8 * time.Second)
			events := 0
			for {
				select {
				case <-netChangeCh:
					events++
					fmt.Printf("event %d: %s\n", events, netSignature())
				case <-deadline:
					stop()
					fmt.Println("events:", events)
					return
				}
			}
		case "--connect":
			autoconnect = true
		}
	}

	sub, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		log.Fatal(err)
	}

	app := NewApp()
	app.forceConnect = autoconnect

	err = wails.Run(&options.App{
		Title:     "JB VPN",
		Width:     1040,
		Height:    700,
		MinWidth:  1040,
		MinHeight: 700,
		Frameless: true,
		// Elevated-копия (--connect) берёт другой ключ блокировки: старый
		// процесс ещё пару секунд живёт и держал бы общий лок — новая копия
		// молча завершалась, и TUN-режим «не подключался».
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: instanceID(autoconnect || isAdmin()),
		},
		BackgroundColour: &options.RGBA{R: 10, G: 11, B: 16, A: 255},
		AssetServer:      &assetserver.Options{Assets: sub},
		// Bind — обязателен: без него в окне нет window.go, и интерфейс
		// рисуется, но ни одна кнопка не работает.
		Bind:          []interface{}{app},
		OnStartup:     app.startup,
		OnShutdown:    app.shutdown,
		OnBeforeClose: app.beforeClose,
		Windows: &windows.Options{
			WebviewIsTransparent:              false,
			WindowIsTranslucent:               false,
			DisableWindowIcon:                 false,
			DisableFramelessWindowDecorations: true,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
