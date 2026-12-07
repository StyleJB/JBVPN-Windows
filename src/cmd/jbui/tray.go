//go:build windows

package main

import (
	_ "embed"
	"sync"

	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Значок в трее: три состояния, как просили — тёмный = выключено, жёлтый =
// идёт подключение, зелёный = подключено. Иконки лежат рядом с исходником и
// вшиваются в бинарник, поэтому установщику не нужно таскать отдельные файлы.

//go:embed trayicons/off.ico
var icoOff []byte

//go:embed trayicons/wait.ico
var icoWait []byte

//go:embed trayicons/on.ico
var icoOn []byte

type trayState int

const (
	trayOff trayState = iota
	trayWait
	trayOn
)

type trayUI struct {
	mu       sync.Mutex
	app      *App
	started  bool
	title    *systray.MenuItem
	status   *systray.MenuItem
	last     trayState
	lastName string
}

var tray = &trayUI{last: trayState(-1)}

// startTray поднимает значок в трее. Вызывается один раз при старте окна.
func (a *App) startTray() {
	tray.mu.Lock()
	if tray.started {
		tray.mu.Unlock()
		return
	}
	tray.started = true
	tray.app = a
	tray.mu.Unlock()

	go systray.Run(tray.onReady, func() {})
}

func (t *trayUI) onReady() {
	systray.SetIcon(icoOff)
	systray.SetTooltip("JB VPN — выключено")
	systray.SetTitle("")

	t.title = systray.AddMenuItem("Подключить", "Включить защищённое соединение")
	go func() {
		for range t.title.ClickedCh {
			t.toggle()
		}
	}()
	t.status = systray.AddMenuItem("Не подключено", "Текущее состояние")
	t.status.Disable()
	systray.AddSeparator()
	show := systray.AddMenuItem("Открыть JB VPN", "Показать окно программы")
	go func() {
		for range show.ClickedCh {
			t.showWindow()
		}
	}()
	systray.AddSeparator()
	quit := systray.AddMenuItem("Выход", "Закрыть JB VPN и снять прокси")
	go func() {
		<-quit.ClickedCh
		t.quit()
	}()

	t.apply(t.last, t.lastName)
}

func (t *trayUI) toggle() {
	if t.app == nil {
		return
	}
	if t.app.GetState().Connected {
		_ = t.app.Disconnect()
		return
	}
	err := t.app.Connect()
	if err != nil {
		t.app.reportErr(err)
	}
}

func (t *trayUI) showWindow() {
	t.mu.Lock()
	app := t.app
	t.mu.Unlock()
	if app == nil || app.ctx == nil {
		return
	}
	runtime.WindowShow(app.ctx)
	runtime.WindowUnminimise(app.ctx)
}

func (t *trayUI) quit() {
	t.mu.Lock()
	app := t.app
	t.mu.Unlock()
	if app != nil {
		app.mu.Lock()
		app.forceQuit = true
		app.mu.Unlock()
		if app.ctx != nil {
			runtime.Quit(app.ctx)
		}
		app.engine.stop()
	}
	systray.Quit()
}

// apply перерисовывает иконку, подсказку и пункты меню под состояние.
func (t *trayUI) apply(st trayState, node string) {
	t.mu.Lock()
	t.last, t.lastName = st, node
	title, status := t.title, t.status
	t.mu.Unlock()

	switch st {
	case trayWait:
		systray.SetIcon(icoWait)
		systray.SetTooltip("JB VPN — подключение…")
	case trayOn:
		systray.SetIcon(icoOn)
		if node != "" {
			systray.SetTooltip("JB VPN — подключено: " + node)
		} else {
			systray.SetTooltip("JB VPN — подключено")
		}
	default:
		systray.SetIcon(icoOff)
		systray.SetTooltip("JB VPN — выключено")
	}

	if title != nil {
		if st == trayOn {
			title.SetTitle("Отключить")
		} else {
			title.SetTitle("Подключить")
		}
		if st == trayWait {
			title.Disable()
		} else {
			title.Enable()
		}
	}
	if status != nil {
		switch st {
		case trayWait:
			status.SetTitle("Подключение…")
		case trayOn:
			if node != "" {
				status.SetTitle("Подключено · " + node)
			} else {
				status.SetTitle("Подключено")
			}
		default:
			status.SetTitle("Не подключено")
		}
	}
}

// traySet — безопасная точка входа из остального кода: трей может быть ещё не
// инициализирован (или выключен настройкой), тогда просто запоминаем состояние.
func (a *App) traySet(st trayState, node string) {
	tray.apply(st, node)
}

func (a *App) reportErr(err error) {
	if err == nil {
		return
	}
	a.mu.Lock()
	a.state.LastError = err.Error()
	a.mu.Unlock()
	a.pushState()
}
