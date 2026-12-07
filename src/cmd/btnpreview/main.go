// btnpreview рендерит кнопку подключения в PNG для визуальной проверки
// без запуска Windows-сборки (используется при разработке).
package main

import (
	"flag"
	"image"
	"image/draw"
	"image/png"
	"log"
	"os"

	"jbvpn/win/internal/powerart"
)

func main() {
	side := flag.Int("side", 176, "размер виджета")
	out := flag.String("out", "/tmp/power.png", "куда писать PNG")
	on := flag.Bool("on", false, "включённое состояние")
	pulse := flag.Float64("pulse", 0.25, "фаза пульсации")
	emblemOnly := flag.Bool("emblem", false, "писать только эмблему")
	flag.Parse()

	shield, err := os.ReadFile("app_shield.png")
	if err != nil {
		log.Fatal(err)
	}
	const sc = 2.0
	w, h := int(float64(*side)*sc), int(float64(*side)*sc)
	img := powerart.Plate(powerart.Opts{
		W: w, H: h, On: *on, Pulse: *pulse, Scale: sc,
		BaseR: 0.031, BaseG: 0.039, BaseB: 0.078,
	})
	// эмблема ~62% внутреннего квадрата
	eh := int(float64(*side) * sc * 0.46)
	em := powerart.Emblem(shield, eh, *on, *pulse)
	if em != nil {
		b := em.Bounds()
		x0 := (w - b.Dx()) / 2
		y0 := (h - b.Dy()) / 2
		draw.Draw(img, image.Rect(x0, y0, x0+b.Dx(), y0+b.Dy()), em, image.Point{}, draw.Over)
	}
	if *emblemOnly {
		if em == nil {
			log.Fatal("эмблема не отрисована")
		}
		dst := image.NewRGBA(em.Bounds())
		for y := 0; y < dst.Bounds().Dy(); y++ {
			for x := 0; x < dst.Bounds().Dx(); x++ {
				dst.Set(x, y, image.Black)
			}
		}
		draw.Draw(dst, dst.Bounds(), em, image.Point{}, draw.Over)
		img = dst
	}
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
}
