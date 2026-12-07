package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"

	"github.com/lxn/walk"
)

// Иконки состояния в трее. Раньше значок не менялся никогда: по нему нельзя
// было понять, идёт трафик через VPN или нет, — а окно часто свёрнуто.

func circleIcon(fill, ring color.RGBA) *image.RGBA {
	const size = 16
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(img, img.Bounds(), image.Transparent, image.Point{}, draw.Src)
	cx, cy := float64(size-1)/2, float64(size-1)/2
	rOut, rIn := 7.2, 4.6
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			d := dx*dx + dy*dy
			switch {
			case d <= rIn*rIn:
				img.Set(x, y, fill)
			case d <= rOut*rOut:
				img.Set(x, y, ring)
			}
		}
	}
	return img
}

// trayIconFor возвращает (и кеширует) иконку состояния: «idle» — отключено,
// «wait» — подключение, «on» — работает.
func (a *App) trayIconFor(state string) *walk.Icon {
	pick := func(cached **walk.Icon, fill, ring color.RGBA) *walk.Icon {
		if *cached != nil {
			return *cached
		}
		ic, err := walk.NewIconFromImage(circleIcon(fill, ring))
		if err != nil {
			return nil
		}
		*cached = ic
		return ic
	}
	switch state {
	case "on":
		return pick(&a.trayOn, color.RGBA{0, 200, 140, 255}, color.RGBA{0, 120, 90, 255})
	case "wait":
		return pick(&a.trayWait, color.RGBA{255, 170, 40, 255}, color.RGBA{160, 100, 20, 255})
	default:
		return pick(&a.trayIdle, color.RGBA{140, 150, 165, 255}, color.RGBA{90, 100, 115, 255})
	}
}

// syncTray обновляет значок и подсказку под текущее состояние.
func (a *App) syncTray() {
	if a.ni == nil {
		return
	}
	state := "idle"
	tip := "JB VPN · отключено"
	switch {
	case a.connecting.Load():
		state, tip = "wait", "JB VPN · подключение…"
	case a.connected:
		state = "on"
		tip = "JB VPN · подключено"
		if s, ok := a.serverByID(a.currentNodeID()); ok {
			tip += " · " + s.Name
			if ms := a.latency(s.ID); ms > 0 {
				tip += fmt.Sprintf(" · %d мс", ms)
			}
		} else if n := a.serverName(); n != "" {
			tip += " · " + n
		}
	}
	if ic := a.trayIconFor(state); ic != nil {
		_ = a.ni.SetIcon(ic)
	}
	if len([]rune(tip)) > 120 {
		tip = strings.TrimSpace(string([]rune(tip)[:120]))
	}
	_ = a.ni.SetToolTip(tip)
}

// currentNodeID — узел действующего ключа.
func (a *App) currentNodeID() string {
	if a.key == nil {
		return ""
	}
	return a.key.Server
}
