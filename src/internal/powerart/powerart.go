// Package powerart рисует растровые слои квадратной кнопки подключения:
// тёмную плитку с неоновой рамкой, внутренний квадрат и эмблему «щит + JB».
//
// Всё считается здесь, без GDI и без walk: это чистые функции над image.RGBA,
// поэтому одинаково работает под Wine и на Windows, а результат можно
// проверить отдельным превью-рендером (см. cmd/btnpreview).
package powerart

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"sync"
)

// Opts — параметры плитки кнопки.
type Opts struct {
	W, H    int     // размер виджета в физических пикселях
	On      bool    // подключено: неон, свечение, пульсация
	Pressed bool    // кнопка нажата
	Hover   bool    // курсор над кнопкой
	Pulse   float64 // 0..1 — фаза пульсации (используется только при On)
	BaseR   float64 // цвет фона страницы под кнопкой (0..1)
	BaseG   float64
	BaseB   float64
	Scale   float64 // коэффициент DPI (1.0 = 96 dpi)
}

// Тёмная палитра кнопки.
var (
	colPlateTop  = rgb(0x0B, 0x0E, 0x21) // #0B0E21
	colPlateBot  = rgb(0x1A, 0x0E, 0x2E) // #1A0E2E
	colInnerTop  = rgb(0x07, 0x0A, 0x16) // #070A16
	colInnerBot  = rgb(0x16, 0x0B, 0x26) // #160B26
	colNeonCold  = rgb(0x22, 0xD3, 0xFF) // #22D3FF — голубой верх рамки
	colNeonWarm  = rgb(0xC6, 0x6B, 0xFF) // #C66BFF — фиолетовый низ рамки
	colNeonPink  = rgb(0xFF, 0x7A, 0xD9) // #FF7AD9 — розовый акцент
	colOffBorder = rgb(0x46, 0x58, 0x7C) // приглушённая рамка в выключенном виде
)

type rgb3 struct{ r, g, b float64 }

func rgb(r, g, b uint8) rgb3 {
	return rgb3{float64(r) / 255, float64(g) / 255, float64(b) / 255}
}

func clamp01(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func mix(a, b rgb3, t float64) rgb3 {
	t = clamp01(t)
	return rgb3{lerp(a.r, b.r, t), lerp(a.g, b.g, t), lerp(a.b, b.b, t)}
}

// sdRoundRect — знаковая дистанция до скруглённого прямоугольника:
// отрицательная внутри, 0 на границе, положительная снаружи.
func sdRoundRect(px, py, cx, cy, hw, hh, r float64) float64 {
	qx := math.Abs(px-cx) - (hw - r)
	qy := math.Abs(py-cy) - (hh - r)
	ax, ay := math.Max(qx, 0), math.Max(qy, 0)
	return math.Hypot(ax, ay) + math.Min(math.Max(qx, qy), 0) - r
}

// Plate рисует плитку кнопки: фон, рамку, внутренний квадрат и свечение.
// Растр непрозрачный — углы закрашиваются цветом фона страницы, поэтому
// белых прямоугольников вокруг кнопки не бывает.
func Plate(o Opts) *image.RGBA {
	w, h := o.W, o.H
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if w < 16 || h < 16 {
		return img
	}
	s := o.Scale
	if s <= 0 {
		s = 1
	}
	sc := func(v float64) float64 { return v * s }

	// Квадратная плитка по центру виджета.
	side := math.Min(float64(w), float64(h)) - sc(2)
	if side < 24 {
		side = math.Min(float64(w), float64(h))
	}
	cx, cy := float64(w)/2, float64(h)/2
	half := side / 2
	radius := math.Min(sc(22), half*0.28)

	// Внутренний квадрат.
	inset := math.Max(sc(9), side*0.075)
	ir := radius * 0.72
	if ir < 2 {
		ir = 2
	}

	pulse := clamp01(o.Pulse)
	// Пульсация: не столько яркость, сколько «дыхание» свечения.
	breath := 0.5 + 0.5*math.Sin(2*math.Pi*pulse)
	// Перелив от холодного к тёплому.
	warm := 0.5 + 0.5*math.Sin(2*math.Pi*pulse-1.1)

	frameW := math.Max(1.2, sc(2.1))
	bloomW := sc(14)
	innerGlowW := sc(10)

	// Яркость неона в выключенном состоянии — только контур, без свечения.
	neonK := 0.0
	if o.On {
		neonK = 0.42 + 0.78*breath
	}
	if o.Pressed {
		neonK *= 0.9
	}
	if o.Hover && !o.On {
		neonK = 0.25
	}

	// Цвет линии как функция вертикали: холодный сверху, тёплый снизу.
	lineAt := func(t float64) rgb3 {
		c := mix(colNeonCold, colNeonWarm, clamp01(t))
		if o.On {
			c = mix(c, colNeonPink, 0.52*warm*clamp01(t))
		}
		return c
	}

	// Градиент подложки: чуть светлее к центру, темнее к краям.
	plateAt := func(t float64) rgb3 {
		c := mix(colPlateTop, colPlateBot, clamp01(t))
		if !o.On {
			c = mix(c, rgb3{0.02, 0.025, 0.05}, 0.35)
		}
		return c
	}
	innerAt := func(t float64) rgb3 {
		c := mix(colInnerTop, colInnerBot, clamp01(t))
		if o.On {
			// «Источник энергии» внутри: подсветка к центру с пульсацией.
			c = mix(c, lineAt(t), 0.10+0.30*breath)
		}
		return c
	}

	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5

			r, g, b := o.BaseR, o.BaseG, o.BaseB

			d := sdRoundRect(px, py, cx, cy, half, half, radius)

			// Внешнее свечение вокруг плитки (только во включённом состоянии).
			if o.On && d > 0 && d < bloomW*1.6 {
				t := clamp01((py - (cy - half)) / side)
				c := lineAt(t)
				a := 0.72 * math.Exp(-d/bloomW) * (0.25 + 0.95*breath)
				if d < sc(3) {
					a *= 1.25
				}
				r = lerp(r, c.r, clamp01(a))
				g = lerp(g, c.g, clamp01(a))
				b = lerp(b, c.b, clamp01(a))
			}

			if d < 0.6 {
				cover := clamp01(0.6 - d) // сглаживание кромки плитки
				t := clamp01((py - (cy - half)) / side)

				// Фон плитки.
				pc := plateAt(t)
				// Мягкий объём: светлее сверху-слева, темнее по краям.
				dx := (px - (cx - half)) / side
				dy := (py - (cy - half)) / side
				lift := 0.10 * math.Exp(-(math.Pow(dx-0.28, 2)+math.Pow(dy-0.16, 2))/0.16)
				if !o.On {
					lift *= 0.6
				}
				pc = mix(pc, rgb3{0.20, 0.26, 0.45}, lift)
				pc = mix(pc, rgb3{0.01, 0.012, 0.03}, 0.35*math.Max(0, math.Abs(dx-0.5)+math.Abs(dy-0.5)-0.45))

				r = lerp(r, pc.r, cover)
				g = lerp(g, pc.g, cover)
				b = lerp(b, pc.b, cover)

				// Внутренний квадрат.
				di := sdRoundRect(px, py, cx, cy, half-inset, half-inset, ir)
				if di < 0.6 {
					icover := clamp01(0.6 - di)
					it := clamp01((py - (cy - half + inset)) / (side - 2*inset))
					ic := innerAt(it)
					r = lerp(r, ic.r, icover)
					g = lerp(g, ic.g, icover)
					b = lerp(b, ic.b, icover)

					// Подсветка по контуру внутреннего квадрата (изнутри).
					if math.Abs(di) < innerGlowW {
						c := lineAt(it)
						a := (0.30 + 0.50*neonK) * math.Exp(-math.Abs(di)/(innerGlowW*0.45)) * icover
						r = lerp(r, c.r, clamp01(a))
						g = lerp(g, c.g, clamp01(a))
						b = lerp(b, c.b, clamp01(a))
					}
					// Сама тонкая линия внутреннего контура.
					if lw := clamp01(frameW*0.55 - math.Abs(di)); lw > 0 {
						c := lineAt(it)
						k := lw * (0.55 + 0.45*neonK)
						r = lerp(r, c.r, clamp01(k))
						g = lerp(g, c.g, clamp01(k))
						b = lerp(b, c.b, clamp01(k))
					}
				}

				// Внешняя рамка: яркая линия + свечение внутрь.
				if o.On || o.Hover {
					c := lineAt(t)
					// свечение внутрь плитки
					gl := math.Exp(-math.Abs(d)/(bloomW*0.40)) * neonK * cover
					r = lerp(r, c.r, clamp01(gl*0.78))
					g = lerp(g, c.g, clamp01(gl*0.78))
					b = lerp(b, c.b, clamp01(gl*0.78))
				}
				// сама линия
				if line := clamp01(frameW/2 - math.Abs(d)); line > 0 {
					if o.On {
						c := lineAt(t)
						k := line * (0.92 + 0.08*breath)
						r = lerp(r, lerp(c.r, 1, 0.30*breath), clamp01(k))
						g = lerp(g, lerp(c.g, 1, 0.30*breath), clamp01(k))
						b = lerp(b, lerp(c.b, 1, 0.30*breath), clamp01(k))
					} else {
						// Плоский контур без свечения.
						k := line * 0.42
						r = lerp(r, colOffBorder.r, k)
						g = lerp(g, colOffBorder.g, k)
						b = lerp(b, colOffBorder.b, k)
					}
				}

				if o.Pressed {
					// Нажатие: легкое затемнение и смещение блика.
					r *= 0.90
					g *= 0.90
					b *= 0.94
				}
			}

			i := img.PixOffset(x, y)
			img.Pix[i+0] = uint8(clamp01(r)*255 + 0.5)
			img.Pix[i+1] = uint8(clamp01(g)*255 + 0.5)
			img.Pix[i+2] = uint8(clamp01(b)*255 + 0.5)
			img.Pix[i+3] = 255
		}
	}
	return img
}

// ---------- эмблема «щит + JB» ----------

var (
	emblemOnce sync.Once
	emblemSrc  *image.RGBA
	emblemOK   bool
)

func loadEmblem(srcPNG []byte) {
	emblemOnce.Do(func() {
		im, err := png.Decode(bytes.NewReader(srcPNG))
		if err != nil {
			return
		}
		b := im.Bounds()
		dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				dst.Set(x, y, im.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		emblemSrc = dst
		emblemOK = true
	})
}

// Emblem рисует щит с буквами JB в неоновом стиле.
//
// h — высота эмблемы в пикселях; on — включённое состояние (свечение, блик,
// перелив); pulse — фаза перелива 0..1.
func Emblem(srcPNG []byte, h int, on bool, pulse float64) *image.RGBA {
	loadEmblem(srcPNG)
	if !emblemOK || h < 8 {
		return nil
	}
	sw, sh := emblemSrc.Bounds().Dx(), emblemSrc.Bounds().Dy()
	w := int(math.Round(float64(h) * float64(sw) / float64(sh)))
	if w < 6 {
		return nil
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))

	// 1. Масштабируем альфу и «светимость» источника.
	alpha := make([]float64, w*h)
	lum := make([]float64, w*h)
	for y := 0; y < h; y++ {
		fy := (float64(y) + 0.5) * float64(sh) / float64(h)
		sy := int(fy)
		if sy >= sh {
			sy = sh - 1
		}
		for x := 0; x < w; x++ {
			fx := (float64(x) + 0.5) * float64(sw) / float64(w)
			sx := int(fx)
			if sx >= sw {
				sx = sw - 1
			}
			si := emblemSrc.PixOffset(sx, sy)
			a := float64(emblemSrc.Pix[si+3]) / 255
			l := (0.299*float64(emblemSrc.Pix[si+0]) +
				0.587*float64(emblemSrc.Pix[si+1]) +
				0.114*float64(emblemSrc.Pix[si+2])) / 255
			alpha[y*w+x] = a
			lum[y*w+x] = l
		}
	}

	// 2. Линии (контур щита и буквы) отдельно от заливки.
	line := make([]float64, w*h)
	for i := range line {
		l := clamp01((lum[i] - 0.34) / 0.28)
		// Гамма < 1 поднимает слабые пиксели кромки: контур и буквы становятся
		// чётче, без «мыла» от масштабирования.
		l = math.Pow(l, 0.75)
		line[i] = l * alpha[i]
	}
	// 3. Размытие линий — свечение вокруг и внутри.
	bloom := boxBlur(line, w, h, maxInt(2, h/14), 2)

	pulse = clamp01(pulse)
	warm := 0.5 + 0.5*math.Sin(2*math.Pi*pulse-1.1)
	breath := 0.5 + 0.5*math.Sin(2*math.Pi*pulse)

	// Цвет контура по вертикали: голубой → фиолетовый → розовый.
	edgeAt := func(t float64) rgb3 {
		t = clamp01(t)
		c := mix(rgb3{0.29, 0.89, 1.0}, rgb3{0.55, 0.48, 1.0}, clamp01(t/0.55))
		if t > 0.55 {
			c = mix(rgb3{0.55, 0.48, 1.0}, rgb3{1.0, 0.48, 0.85}, clamp01((t-0.55)/0.45))
		}
		if on {
			// Перелив: чем теплее фаза, тем больше розового внизу.
			c = mix(c, mix(c, colNeonPink, 0.55), 0.55*warm*clamp01(t))
		}
		return c
	}
	fillAt := func(t float64) rgb3 {
		c := mix(rgb3{0.026, 0.041, 0.106}, rgb3{0.078, 0.036, 0.145}, clamp01(t))
		if !on {
			c = mix(c, rgb3{0.028, 0.036, 0.07}, 0.55)
		}
		return c
	}

	for y := 0; y < h; y++ {
		t := float64(y) / float64(h-1)
		for x := 0; x < w; x++ {
			i := y*w + x
			if alpha[i] <= 0 && bloom[i] <= 0.002 {
				continue
			}
			bl := bloom[i]
			e := edgeAt(t)

			// Заливка щита: тёмный градиент с внутренней подсветкой у контура.
			fr, fg, fb := 0.0, 0.0, 0.0
			fa := 0.0
			if alpha[i] > 0 {
				f := fillAt(t)
				inner := 0.55 * bl
				if !on {
					inner *= 0.25
				}
				fr = f.r + (e.r-f.r)*clamp01(inner)
				fg = f.g + (e.g-f.g)*clamp01(inner)
				fb = f.b + (e.b-f.b)*clamp01(inner)
				fa = alpha[i] * 0.92
			}

			// Сам контур и буквы.
			ln := line[i]
			if ln > 0 {
				// Глянцевый блик по диагонали.
				gloss := 1.0
				if on {
					band := 0.55*float64(x)/float64(w) + 0.45*t
					gloss = 1.0 + 0.45*clamp01(1-math.Abs(band-0.42)*2.6)
				} else {
					gloss = 0.85
				}
				lr := clamp01((e.r*0.85 + 0.15) * gloss)
				lg := clamp01((e.g*0.85 + 0.15) * gloss)
				lb := clamp01((e.b*0.85 + 0.15) * gloss)
				if !on {
					// Выключено: ровный приглушённый контур.
					lr, lg, lb = 0.45, 0.51, 0.66
				}
				// Линии поверх заливки.
				na := ln + fa*(1-ln)
				if na > 0 {
					fr = (lr*ln + fr*fa*(1-ln)) / na
					fg = (lg*ln + fg*fa*(1-ln)) / na
					fb = (lb*ln + fb*fa*(1-ln)) / na
					fa = na
				}
			}

			// Внешнее свечение вокруг эмблемы.
			if on && bl > 0.002 {
				a := clamp01(bl * (0.45 + 0.60*breath))
				if alpha[i] > 0 {
					a *= 0.35
				}
				if a > 0 {
					gkR, gkG, gkB := e.r, e.g, e.b
					na := a + fa*(1-a)
					if na > 0 {
						fr = (gkR*a + fr*fa*(1-a)) / na
						fg = (gkG*a + fg*fa*(1-a)) / na
						fb = (gkB*a + fb*fa*(1-a)) / na
						fa = na
					}
				}
			}

			if fa <= 0.002 {
				continue
			}
			o := out.PixOffset(x, y)
			out.Pix[o+0] = uint8(clamp01(fr)*255 + 0.5)
			out.Pix[o+1] = uint8(clamp01(fg)*255 + 0.5)
			out.Pix[o+2] = uint8(clamp01(fb)*255 + 0.5)
			out.Pix[o+3] = uint8(clamp01(fa)*255 + 0.5)
		}
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// boxBlur — приближение гауссова размытия: несколько проходов бокс-фильтра.
func boxBlur(src []float64, w, h, r, passes int) []float64 {
	if r < 1 || w < 2 || h < 2 {
		dst := make([]float64, len(src))
		copy(dst, src)
		return dst
	}
	cur := make([]float64, len(src))
	copy(cur, src)
	tmp := make([]float64, len(src))
	for p := 0; p < passes; p++ {
		// горизонтальный проход
		for y := 0; y < h; y++ {
			row := y * w
			acc := 0.0
			for x := -r; x <= r; x++ {
				if x >= 0 && x < w {
					acc += cur[row+x]
				}
			}
			n := float64(2*r + 1)
			for x := 0; x < w; x++ {
				tmp[row+x] = acc / n
				if x-r >= 0 {
					acc -= cur[row+x-r]
				}
				if x+r+1 < w {
					acc += cur[row+x+r+1]
				}
			}
		}
		// вертикальный проход
		for x := 0; x < w; x++ {
			acc := 0.0
			for y := -r; y <= r; y++ {
				if y >= 0 && y < h {
					acc += tmp[y*w+x]
				}
			}
			n := float64(2*r + 1)
			for y := 0; y < h; y++ {
				cur[y*w+x] = acc / n
				if y-r >= 0 {
					acc -= tmp[(y-r)*w+x]
				}
				if y+r+1 < h {
					acc += tmp[(y+r+1)*w+x]
				}
			}
		}
	}
	return cur
}
