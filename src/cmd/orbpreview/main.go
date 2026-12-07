// orbpreview рисует кнопку-орб «Ночной пульт» в PNG для визуальной проверки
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

func bg(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		t := float64(y) / float64(h-1)
		r := 0x18 + (0x30-0x18)*t
		g := 0x0E + (0x1C-0x0E)*t
		b := 0x0A + (0x13-0x0A)*t
		for x := 0; x < w; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(r)
			img.Pix[i+1] = byte(g)
			img.Pix[i+2] = byte(b)
			img.Pix[i+3] = 255
		}
	}
	return img
}

func main() {
	side := flag.Int("side", 132, "размер орба в дизайн-пикселях")
	sc := flag.Float64("scale", 2.0, "масштаб рендера")
	out := flag.String("out", "/tmp/orb.png", "куда писать PNG")
	flag.Parse()

	n := int(float64(*side) * *sc)
	states := []struct {
		name string
		o    powerart.OrbOpts
	}{
		{"off", powerart.OrbOpts{W: n, H: n, Scale: *sc}},
		{"on", powerart.OrbOpts{W: n, H: n, Scale: *sc, On: true, Pulse: 0.25}},
		{"hover", powerart.OrbOpts{W: n, H: n, Scale: *sc, Hover: true}},
		{"busy", powerart.OrbOpts{W: n, H: n, Scale: *sc, Busy: true}},
	}
	gap := int(12 * *sc)
	W := len(states)*n + (len(states)+1)*gap
	H := n + 2*gap
	canvas := bg(W, H)
	for i, s := range states {
		o := powerart.Orb(s.o)
		x0 := gap + i*(n+gap)
		draw.Draw(canvas, image.Rect(x0, gap, x0+n, gap+n), o, image.Point{}, draw.Over)
	}

	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, canvas); err != nil {
		log.Fatal(err)
	}
}
