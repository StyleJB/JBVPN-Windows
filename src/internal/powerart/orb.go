package powerart

import (
	"image"
	"math"
)

// OrbOpts — параметры круглой кнопки подключения «орб» (оформление
// «Ночной пульт»): кольцо-градиент фиолетовый→циан, тёмный диск внутри,
// неоновый ореол вокруг и значок питания.
type OrbOpts struct {
	W, H    int     // размер виджета в физических пикселях (квадрат)
	On      bool    // подключено: свечение ярче и пульсирует
	Hover   bool    // курсор над кнопкой
	Pressed bool    // нажата
	Busy    bool    // идёт подключение: кольцо приглушено, ореол ровный
	Pulse   float64 // 0..1 — фаза пульсации (только при On)
	Scale   float64 // DPI: 1.0 = 96 dpi
}

// Цвета орба.
var (
	orbViolet = rgb(0x7C, 0x5C, 0xFF) // #7C5CFF
	orbCyan   = rgb(0x22, 0xD3, 0xEE) // #22D3EE
	orbBlue   = rgb(0x4F, 0x7C, 0xFF) // #4F7CFF
	orbInner1 = rgb(0x1B, 0x25, 0x40) // центр диска
	orbInner2 = rgb(0x0C, 0x11, 0x1E) // край диска
)

func mix3(a, b, c rgb3, t float64) rgb3 {
	// три опорных цвета по кругу: 0 → violet, 0.5 → cyan, 1 → violet
	if t < 0.5 {
		return mix(a, b, t*2)
	}
	return mix(b, c, (t-0.5)*2)
}

// Orb рисует кнопку-орб. Углы прозрачные: картинка кладётся поверх карточки
// и ореол мягко растворяется на её фоне.
func Orb(o OrbOpts) *image.RGBA {
	w, h := o.W, o.H
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if w < 24 || h < 24 {
		return img
	}
	fw, fh := float64(w), float64(h)
	cx, cy := fw/2, fh/2
	sc := o.Scale
	if sc <= 0 {
		sc = 1
	}
	rout := math.Min(fw, fh) / 2 // предел ореола
	R := rout * 0.735            // радиус кольца
	ringW := math.Max(1.7*sc, R*0.036)

	// сила свечения
	// Свечение намеренно сдержанное: раньше орб «горел» широким неоновым
	// пятном и кнопка выглядела засвеченной. Теперь это тонкая подсветка
	// у кольца, а не ореол на пол-карточки.
	glow := 0.30
	switch {
	case o.Busy:
		glow = 0.22
	case o.On:
		glow = 0.50
	}
	if o.Hover {
		glow *= 1.15
	}
	if o.Pressed {
		glow *= 0.9
	}
	if o.On {
		// мягкая пульсация 0.86..1.0
		glow *= 0.90 + 0.10*math.Sin(o.Pulse*2*math.Pi)
	}
	haloK := math.Max(1.6*sc, rout*0.075) // «длина» ореола

	// значок питания
	arcR := R * 0.30
	gapHalf := 0.42 // радиан — разрыв дуги сверху
	barHalf := math.Max(1.5*sc, R*0.030)
	barTop := cy - R*0.50
	barBot := cy - R*0.02

	ringA := 0.95
	if o.Busy {
		ringA = 0.55
	}
	if !o.On && !o.Busy {
		ringA = 0.78
	}

	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			dx, dy := px-cx, py-cy
			d := math.Hypot(dx, dy)

			// цвет кольца зависит от угла: сверху циан, слева фиолетовый,
			// справа синий — градиент «по кругу» без conic-gradient
			ang := math.Atan2(dy, dx) // -pi..pi, 0 = вправо
			t := 0.5 + 0.5*math.Sin(ang+2.55)
			c3 := mix3(orbViolet, orbCyan, orbBlue, t)
			cr, cg, cb := c3.r, c3.g, c3.b

			var r, g, b, a float64

			// --- ореол снаружи кольца ---
			if d > R-ringW {
				k := (d - (R - ringW)) / haloK
				if k < 3.5 {
					ha := glow * 0.32 * math.Exp(-k*1.35)
					if ha > 0.002 {
						r, g, b = cr, cg, cb
						a = ha
					}
				}
			}

			// --- тёмный диск внутри ---
			if inner := R - ringW; d < inner+1 {
				cover := clamp01(inner + 0.5 - d)
				if cover > 0 {
					rr := d / inner
					dr, dg, db := orbInner1.r, orbInner1.g, orbInner1.b
					dr = lerp(dr, orbInner2.r, rr*rr)
					dg = lerp(dg, orbInner2.g, rr*rr)
					db = lerp(db, orbInner2.b, rr*rr)
					// внутреннее свечение у кромки — «подсветка изнутри»
					edge := math.Exp(-(inner - d) / (math.Max(2.5*sc, R*0.16)))
					eg := glow * 0.34 * edge
					dr = lerp(dr, cr*0.9, eg)
					dg = lerp(dg, cg*0.9, eg)
					db = lerp(db, cb*0.9, eg)
					// нажатие/наведение слегка меняют яркость диска
					if o.Pressed {
						dr, dg, db = dr*0.9, dg*0.9, db*0.9
					} else if o.Hover {
						dr, dg, db = dr*1.10, dg*1.10, db*1.10
					}
					// композит поверх ореола
					r = dr*cover + r*(1-cover)
					g = dg*cover + g*(1-cover)
					b = db*cover + b*(1-cover)
					a = cover + a*(1-cover)
				}
			}

			// --- само кольцо ---
			ringD := math.Abs(d - R)
			if ringD < ringW {
				line := clamp01(1 - ringD/ringW)
				line = math.Pow(line, 0.75)
				// ядро кольца светлее — «неоновая трубка»
				k2 := 0.55 + 0.45*math.Exp(-ringD*ringD/(ringW*ringW*0.25))
				lr := lerp(cr, 1, 0.28*k2)
				lg := lerp(cg, 1, 0.28*k2)
				lb := lerp(cb, 1, 0.28*k2)
				la := ringA * line
				r = lr*la + r*(1-la)
				g = lg*la + g*(1-la)
				b = lb*la + b*(1-la)
				a = la + a*(1-la)
			}

			// --- значок питания ---
			if d < R*0.86 {
				var ga float64
				// дуга
				if arcD := math.Abs(d - arcR); arcD < ringW*1.15 {
					angAbs := math.Abs(math.Remainder(ang+math.Pi/2, 2*math.Pi)) // 0 = вверх
					if angAbs > gapHalf {
						ga = clamp01(1-arcD/(ringW*1.15)) * 0.98
					}
				}
				// вертикальная черта
				if math.Abs(dx) < barHalf && py > barTop && py < barBot {
					ga = 1
				}
				// скругления концов черты
				if math.Hypot(dx, py-barTop) < barHalf || math.Hypot(dx, py-barBot) < barHalf {
					ga = 1
				}
				if ga > 0 {
					gc := 0.93
					if o.Busy {
						gc = 0.62
					}
					r = lerp(r, 1.0, ga*gc)
					g = lerp(g, 1.0, ga*gc)
					b = lerp(b, 1.0, ga*gc)
					a = lerp(a, 1.0, ga*gc)
				}
			}

			// лёгкий блик сверху слева по кольцу
			if ringD < ringW*2.4 {
				nx, ny := dx/R, dy/R
				hl := math.Exp(-(math.Pow(nx+0.55, 2) + math.Pow(ny+0.75, 2)) * 3.2)
				if hl > 0.01 {
					k3 := hl * 0.22 * clamp01(1-ringD/(ringW*2.4))
					r = lerp(r, 1, k3)
					g = lerp(g, 1, k3)
					b = lerp(b, 1, k3)
					a = lerp(a, 1, k3*0.8)
				}
			}

			// Мягкое затухание к краю картинки: ореол не должен обрезаться
			// квадратом битмапа — иначе на стыке с карточкой видна ступенька.
			if edge := (rout - d) / (rout * 0.30); edge < 1 {
				if edge <= 0 {
					continue
				}
				a *= edge * edge * (3 - 2*edge)
			}
			if a <= 0.002 {
				continue
			}
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clamp01(r)*255 + 0.5)
			img.Pix[i+1] = byte(clamp01(g)*255 + 0.5)
			img.Pix[i+2] = byte(clamp01(b)*255 + 0.5)
			img.Pix[i+3] = byte(clamp01(a)*255 + 0.5)
		}
	}
	return img
}
