package main

import (
	"log"
	"math"
	"unsafe"

	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// Масштаб интерфейса под DPI и под маленькие экраны.
//
// Почему это нужно: шрифты в walk задаются в пунктах и Windows сама растит их
// при масштабе 125–150%, а все размеры окна, кнопок и отступов в макете — в
// пикселях. Без пересчёта на ноутбуке с масштабом 150% текст крупный, а плашки
// под ним прежние: подписи не помещаются в кнопки, а окно 520×760 в физических
// точках (780×1140) не влезает в экран 1366×768 и обрезается снизу.
//
// Теперь макет задан в «проектных» точках 96 DPI, а initUI() считает один
// коэффициент uiScale: системный DPI плюс поправка, чтобы окно целиком
// помещалось в рабочую область экрана (без панели задач). Все размеры идут
// через S()/SS()/SM(), все кегли — через PT(), поэтому пропорции одинаковы
// на любом масштабе и разрешении.

// spiGetWorkArea — win.SPI_GETWORKAREA (в lxn/win константа не объявлена).
const spiGetWorkArea = 0x0030

var (
	uiScale = 1.0
	uiDPI   = 96
	workW   int
	workH   int
)

// Проектный размер окна (96 DPI).
const (
	// Проектные размеры окна должны совпадать с фактическими из app.go
	// (Size: SS(560, 918)): по ним считается масштаб под рабочую область.
	// В 1.9.11 здесь остались 520×760 от прежней вёрстки — окно 918 px при
	// масштабе 0.91 выходило 835 px и не влезало в 728 px рабочей области:
	// низ окна (вход в личный кабинет) уезжал за край экрана.
	designW = 560
	designH = 918
	// Заголовок окна и небольшой запас, чтобы окно не прилипало к краям.
	chromeH = 34
	chromeW = 24
)

// initUI вызывается один раз до создания окна.
func initUI() {
	dpi := 96
	if hdc := win.GetDC(0); hdc != 0 {
		if v := int(win.GetDeviceCaps(hdc, win.LOGPIXELSX)); v >= 96 {
			dpi = v
		}
		win.ReleaseDC(0, hdc)
	}
	uiDPI = dpi
	scale := float64(dpi) / 96.0

	var r win.RECT
	if win.SystemParametersInfo(spiGetWorkArea, 0, unsafe.Pointer(&r), 0) {
		workW = int(r.Right - r.Left)
		workH = int(r.Bottom - r.Top)
	}
	if workW > 0 && workH > 0 {
		if scale*designH > float64(workH-chromeH) {
			scale = float64(workH-chromeH) / designH
		}
		if scale*designW > float64(workW-chromeW) {
			scale = float64(workW-chromeW) / designW
		}
		// Ниже 0.7 интерфейс становится нечитаемым — лучше пусть окно
		// чуть выйдет за край, чем превратится в нечитаемую мозаику.
		if scale < 0.7 {
			scale = 0.7
		}
	}
	uiScale = scale
	log.Printf("масштаб интерфейса: %.2f (DPI %d, рабочая область %dx%d)", uiScale, uiDPI, workW, workH)
}

// S переводит проектную величину в пиксели экрана.
func S(v int) int {
	if v == 0 {
		return 0
	}
	n := int(math.Round(float64(v) * uiScale))
	if n == 0 && v > 0 {
		return 1
	}
	return n
}

// SS — размер из проектных точек (для декларативного описания окна walk).
func SS(w, h int) Size { return Size{Width: S(w), Height: S(h)} }

// SM — отступы из проектных точек.
func SM(m Margins) Margins {
	return Margins{Left: S(m.Left), Top: S(m.Top), Right: S(m.Right), Bottom: S(m.Bottom)}
}

// PT — кегль из проектных пунктов. Пункты Windows уже умножает на DPI, поэтому
// делим на DPI-коэффициент и оставляем только поправку uiScale: при штатном
// масштабе (120/144 DPI без подгонки под экран) кегль остаётся прежним.
func PT(pt int) int {
	v := int(math.Round(float64(pt) * uiScale * 96.0 / float64(uiDPI)))
	if v < 7 {
		v = 7
	}
	return v
}
