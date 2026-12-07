//go:build uipreview

package main

import (
	"image/png"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/lxn/walk"

	"jbvpn/win/internal/powerart"
)

// maybePreview наполняет интерфейс демо-данными при сборке с тегом uipreview
// (нужно только для скриншотов дизайна; в обычной сборке функции нет).
func previewActive() bool { return os.Getenv("JBVPN_UIPREVIEW") == "1" }

func (a *App) previewFill() {
	dumpOrb()
	dumpRowPlate()
	a.session = &Session{Email: "ivan@example.com", Node: "s2"}
	if a.loginPanel != nil {
		a.loginPanel.SetVisible(false)
	}
	a.mainPanel.SetVisible(true)
	a.mw.SetTitle("JB VPN — ivan@example.com")
	a.whoLabel.SetText("ivan@example.com")
	a.subLabel.SetText("Подписка активна · 24 дн.")

	a.latMu.Lock()
	a.lat = map[string]int{"s1": 38, "s2": 21, "s3": 168, "s4": 46}
	a.ws = map[string]bool{"s1": true, "s2": true, "s3": true, "s4": true}
	a.latMu.Unlock()

	str := func(s string) *string { return &s }
	a.servers = []Server{
		{ID: "s1", Name: "Амстердам", Host: "nl.jbvpn.ru", Port: 19502, Protocol: "vless", Kind: "vless", Enabled: true, Online: true, Clients: 14},
		{ID: "s2", Name: "Хельсинки", Host: "78.17.187.4", Port: 443, Protocol: "vless", Kind: "vless", Enabled: true, Online: true, Clients: 9},
		{ID: "s3", Name: "Финикс", Host: "us.jbvpn.ru", Port: 443, Protocol: "vless", Kind: "vless", Enabled: true, Online: true, Clients: 3},
		{ID: "s4", Name: "Франкфурт", Host: "de.jbvpn.ru", Port: 48390, Protocol: "vless", Kind: "vless", Enabled: true, Online: true, Clients: 6},
	}
	a.cfg = &AppConfig{Account: &Account{Email: "ivan@example.com"}, Servers: a.servers}
	a.key = &Key{Server: "s2", ServerName: "Хельсинки", UUID: "demo", Vless: str("vless://demo@78.17.187.4:443")}
	a.setSelectedNodeID("s2")
	a.refreshServerModel()

	if a.hero != nil {
		// JBVPN_PREVIEW_OFF=1 — снимок «до подключения»: состояние «Соединение
		// выключено», плитки в положении «выкл». Нужен, чтобы проверять
		// читаемость подписей в обоих состояниях.
		if os.Getenv("JBVPN_PREVIEW_OFF") == "1" {
			a.hero.SetOn(false)
			a.hero.SetStatusText("Соединение выключено")
			a.hero.SetTone(colMuted)
			a.hero.SetSub("VLESS · " + appVersion)
		} else {
			a.hero.SetOn(true)
			a.hero.SetStatusText("Подключено")
			a.hero.SetTone(colMint)
			a.hero.SetSub("Ключ: Хельсинки")
			a.hero.SetFact("↓ 12,4 Мбит/с · ↑ 3,1 Мбит/с · 1,2 ГБ")
		}
	}
	if a.autostartCB != nil {
		a.autostartCB.SetChecked(true)
	}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		a.mw.Synchronize(func() { dumpBounds(a.mw) })
	}()
}

// dumpOrb сохраняет картинку орба рядом с логом — для сверки цветов при отладке.
func dumpRowPlate() {
	if os.Getenv("JBVPN_BOUNDS") != "1" {
		return
	}
	img := rowRaster(492, 40, 0x000000, 0.28, 0)
	f, err := os.Create(filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN", "rowplate.png"))
	if err != nil {
		return
	}
	_ = png.Encode(f, img)
	f.Close()
	// «наведение» — белая плашка 6%: проверяем, что RGB премножен на альфу,
	// иначе GDI рисует её почти белой полосой
	hot := rowRaster(492, 40, 0x00FFFFFF, 0.06, 0)
	o := hot.PixOffset(246, 20)
	log.Printf("PLATEDBG sel px=%v hot px=%v", img.Pix[img.PixOffset(246, 20):img.PixOffset(246, 20)+4], hot.Pix[o:o+4])
}

func dumpOrb() {
	if os.Getenv("JBVPN_ORBDUMP") != "1" {
		return
	}
	for _, side := range []int{74, 103} {
		img := powerart.Orb(powerart.OrbOpts{W: side, H: side, On: true, Scale: 1})
		f, err := os.Create(filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN", "orb"+string(rune('0'+side%10))+".png"))
		if err != nil {
			continue
		}
		_ = png.Encode(f, img)
		f.Close()
	}
}

// dumpBounds печатает в журнал прямоугольники всех виджетов — так проверяют,
// что элементы стоят на своих местах (JBVPN_BOUNDS=1).
func dumpBounds(root walk.Container) {
	if os.Getenv("JBVPN_BOUNDS") != "1" {
		return
	}
	var walkRec func(w walk.Widget, depth int)
	walkRec = func(w walk.Widget, depth int) {
		if w == nil {
			return
		}
		typ := reflect.TypeOf(w)
		name := "?"
		if typ != nil {
			if typ.Kind() == reflect.Ptr {
				typ = typ.Elem()
			}
			name = typ.Name()
		}
		b := w.BoundsPixels()
		log.Printf("BOUNDS %*s%s x=%d y=%d w=%d h=%d vis=%v",
			depth*2, "", name, b.X, b.Y, b.Width, b.Height, w.Visible())
		if ctr, ok := w.(walk.Container); ok {
			ch := ctr.Children()
			for i := 0; i < ch.Len(); i++ {
				walkRec(ch.At(i), depth+1)
			}
		}
	}
	rootCh := root.Children()
	for i := 0; i < rootCh.Len(); i++ {
		walkRec(rootCh.At(i), 0)
	}
}
