package main

// Кастомная шапка окна (1.9.11).
//
// Просьба пользователя: «сверху в правом углу три значка — свернуть,
// восстановить и закрыть». Системный заголовок walk.MainWindow даёт свои
// кнопки, но они не попадают в тёмную брендовую шапку и на части систем
// выглядят светлой полосой поверх градиента. Здесь окно переводится в
// безрамочный режим: заголовок Windows убирается (WS_CAPTION), а клиентская
// область растягивается на всё окно. Перетаскивание и изменение размера
// возвращаются вручную через WM_NCHITTEST — так окно остаётся обычным
// перетаскиваемым/растягиваемым, но рисует шапку само.
//
// Осторожно: колбэк WndProc вызывается из Windows, паника внутри него
// роняет процесс без стека. Поэтому весь обработчик обёрнут в recover.

import (
	"fmt"
	"runtime/debug"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// customChrome — подкласс окна: безрамочный вид + зона перетаскивания.
type customChrome struct {
	hwnd     win.HWND
	prevProc uintptr
	topH     int32
	// deadRight — ширина правого участка шапки, занятого кнопками. Там
	// HTCAPTION не отдаём, иначе клик по «свернуть» превращался бы в
	// перетаскивание окна, и walk не увидел бы нажатие.
	deadRight int32
}

// newCustomChrome включает безрамочный режим у готового окна.
// topH — высота собственной шапки в пикселях: выше неё клик считается
// заголовком и перетаскивает окно.
func newCustomChrome(mw *walk.MainWindow, topH int) *customChrome {
	if mw == nil {
		return nil
	}
	hwnd := mw.Handle()
	if hwnd == 0 {
		return nil
	}
	c := &customChrome{hwnd: hwnd, topH: int32(topH)}

	// Убираем системный заголовок, оставляя рамку изменения размера и
	// системное меню (Alt+F4, меню по правому клику на панели задач).
	style := uint32(win.GetWindowLong(hwnd, win.GWL_STYLE))
	style &^= uint32(win.WS_CAPTION)
	style |= uint32(win.WS_THICKFRAME | win.WS_SYSMENU | win.WS_MINIMIZEBOX | win.WS_MAXIMIZEBOX)
	win.SetWindowLongPtr(hwnd, win.GWL_STYLE, uintptr(style))

	c.prevProc = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, syscall.NewCallback(c.wndProc))
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0,
		win.SWP_FRAMECHANGED|win.SWP_NOSIZE|win.SWP_NOMOVE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	return c
}

// wndProc — подменённая оконная процедура.
func (c *customChrome) wndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			writeCrash(appDir(), fmt.Sprintf("panic в chrome.wndProc (msg=0x%X): %v\n%s", msg, r, debug.Stack()))
			ret = win.DefWindowProc(hwnd, msg, wParam, lParam)
		}
	}()

	switch msg {
	case win.WM_NCCALCSIZE:
		// Клиентская область = всё окно: рамки и заголовка больше нет.
		if wParam != 0 {
			return 0
		}
	case win.WM_GETMINMAXINFO:
		// Без системного заголовка развёрнутое окно иначе накрывает панель
		// задач: подсказываем Windows рабочую область монитора.
		// lParam — указатель, переданный системой. Переинтерпретируем его
		// через адрес самого параметра: прямая конверсия uintptr→Pointer
		// ругается в go vet (unsafeptr), хотя здесь она корректна.
		if mmi := (*win.MINMAXINFO)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam))); mmi != nil {
			if hmon := win.MonitorFromWindow(hwnd, win.MONITOR_DEFAULTTONEAREST); hmon != 0 {
				var mi win.MONITORINFO
				mi.CbSize = uint32(unsafe.Sizeof(mi))
				if win.GetMonitorInfo(hmon, &mi) {
					mmi.PtMaxPosition.X = mi.RcWork.Left - mi.RcMonitor.Left
					mmi.PtMaxPosition.Y = mi.RcWork.Top - mi.RcMonitor.Top
					mmi.PtMaxSize.X = mi.RcWork.Right - mi.RcWork.Left
					mmi.PtMaxSize.Y = mi.RcWork.Bottom - mi.RcWork.Top
					return 0
				}
			}
		}
	case win.WM_NCHITTEST:
		res := win.CallWindowProc(c.prevProc, hwnd, msg, wParam, lParam)
		if res != win.HTCLIENT {
			return res
		}
		// lParam — экранные координаты курсора (знаковые 16-битные).
		x := int32(int16(lParam & 0xFFFF))
		y := int32(int16((lParam >> 16) & 0xFFFF))
		var rc win.RECT
		if !win.GetWindowRect(hwnd, &rc) {
			return win.HTCLIENT
		}
		if !win.IsZoomed(hwnd) {
			b := int32(S(7))
			left := x < rc.Left+b
			right := x >= rc.Right-b
			top := y < rc.Top+b
			bottom := y >= rc.Bottom-b
			switch {
			case top && left:
				return win.HTTOPLEFT
			case top && right:
				return win.HTTOPRIGHT
			case bottom && left:
				return win.HTBOTTOMLEFT
			case bottom && right:
				return win.HTBOTTOMRIGHT
			case left:
				return win.HTLEFT
			case right:
				return win.HTRIGHT
			case top:
				return win.HTTOP
			case bottom:
				return win.HTBOTTOM
			}
		}
		// Верхняя полоса — заголовок: тянем окно, двойной клик разворачивает
		// (это делает DefWindowProc по HTCAPTION).
		if y < rc.Top+c.topH && x < rc.Right-c.deadRight {
			return win.HTCAPTION
		}
		return win.HTCLIENT
	}
	return win.CallWindowProc(c.prevProc, hwnd, msg, wParam, lParam)
}

// SetDeadRight задаёт ширину правой зоны шапки с кнопками (в пикселях).
func (c *customChrome) SetDeadRight(px int) {
	if c == nil {
		return
	}
	c.deadRight = int32(px)
}

// ---------- действия кнопок ----------

// Close имитирует системную кнопку «закрыть»: посылаем WM_CLOSE, чтобы
// сработал обычный обработчик Closing (при активном подключении окно
// уходит в трей, а не рвёт сессию молча).
func (c *customChrome) Close() {
	if c == nil {
		return
	}
	win.PostMessage(c.hwnd, win.WM_CLOSE, 0, 0)
}

func (c *customChrome) Minimize() {
	if c == nil {
		return
	}
	win.ShowWindow(c.hwnd, win.SW_MINIMIZE)
}

// ToggleMaximize разворачивает окно или возвращает прежний размер.
// Возвращает true, если окно теперь развёрнуто.
func (c *customChrome) ToggleMaximize() bool {
	if c == nil {
		return false
	}
	if win.IsZoomed(c.hwnd) {
		win.ShowWindow(c.hwnd, win.SW_RESTORE)
		return false
	}
	win.ShowWindow(c.hwnd, win.SW_MAXIMIZE)
	return true
}
