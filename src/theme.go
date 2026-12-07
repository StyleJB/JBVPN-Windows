package main

import (
	"fmt"
	"image"
	"math"
	"runtime/debug"
	"sync"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// Тёмная брендовая тема JB VPN (1.7.1).
//
// Правила, выведенные из падения 1.5.2: в отрисовке НЕ используем GDI-перья и
// walk.GradientBrush (он отдаёт nil-логическую кисть и роняет процесс внутри
// gdi32). Всё сложное (градиенты, свечение, скругления) рисуется в память и
// выводится одним DrawImageStretchedPixels; текст — DrawTextPixels.

// Палитра бренда (0x00BBGGRR, как win.RGB).
const (
	colBgTop    = 0x00180E0A // #0A0E18
	colBgBottom = 0x00301C13 // #131C30
	colText     = 0x00FBEEE8 // #E8EEFB
	colMuted    = 0x00B4998D // #8D99B4
	colDim      = 0x00C8B08F // #8FB0C8
	colMint     = 0x00B7E76E // #6EE7B7
	colCyan     = 0x00FFE500 // #00E5FF
	colOnAccent = 0x00190C07 // #070C19 — тёмный текст на мятно-циановой кнопке
	colDanger   = 0x006C5DFF // #FF5D6C
	colWarn     = 0x004CB4E9 // #E9B44C
)

// ---------- шрифты ----------

var (
	themeFontsOnce sync.Once
	fHeroTitle     *walk.Font
	fHeroSub       *walk.Font
	fBtn           *walk.Font
	fCheck         *walk.Font
	fCheckMark     *walk.Font
	fBadge         *walk.Font
	fInput         *walk.Font
)

func themeFonts() {
	themeFontsOnce.Do(func() {
		newFont := func(family string, size int, bold bool) *walk.Font {
			style := walk.FontStyle(0)
			if bold {
				style = walk.FontBold
			}
			if f, err := walk.NewFont(family, size, style); err == nil {
				return f
			}
			return nil
		}
		fHeroTitle = newFont("Segoe UI Semibold", PT(19), true)
		if fHeroTitle == nil {
			fHeroTitle = newFont("Segoe UI", PT(19), true)
		}
		fHeroSub = newFont("Segoe UI", PT(9), false)
		fBtn = newFont("Segoe UI Semibold", PT(10), true)
		if fBtn == nil {
			fBtn = newFont("Segoe UI", PT(10), true)
		}
		fCheck = newFont("Segoe UI", PT(9), false)
		fCheckMark = newFont("Segoe UI", PT(9), true)
		fBadge = newFont("Segoe UI", PT(8), false)
		fInput = newFont("Segoe UI", PT(10), false)
	})
}

// ---------- вспомогательное ----------

func rgbParts(c walk.Color) (float64, float64, float64) {
	return float64(c&0xFF) / 255, float64((c>>8)&0xFF) / 255, float64((c>>16)&0xFF) / 255
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// sdRound — знаковая дистанция до скруглённого прямоугольника (<0 внутри).
func sdRound(px, py, cx, cy, hw, hh, r float64) float64 {
	qx := math.Abs(px-cx) - (hw - r)
	qy := math.Abs(py-cy) - (hh - r)
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

// accentGradient — цвет точки горизонтального градиента мята→циан.
func accentGradient(t float64) (float64, float64, float64) {
	// «Ночной пульт»: фиолетовый край → циан. Прежняя мята ушла в историю —
	// она спорила с фиолетовым кольцом кнопки подключения.
	r1, g1, b1 := rgbParts(colViolet)
	r2, g2, b2 := rgbParts(colCyanAcc)
	t = clampF(t, 0, 1)
	return r1 + (r2-r1)*t, g1 + (g2-g1)*t, b1 + (b2-b1)*t
}

func shade(v float64, k float64) float64 { return clampF(v*k, 0, 1) }

// cursorInside сообщает, находится ли курсор над данным окном.
func cursorInside(hwnd win.HWND) bool {
	var pt win.POINT
	if !win.GetCursorPos(&pt) {
		return false
	}
	under := win.WindowFromPoint(pt)
	return under == hwnd
}

// ---------- шапка окна ----------

// HeroBand — верхняя полоса с логотипом и названием. Рисует собственный
// градиент в тон фона окна, поэтому стык не виден.
type HeroBand struct {
	*walk.CustomWidget
	mu     sync.Mutex
	raster *walk.Bitmap
	rw, rh int
}

func NewHeroBand(parent walk.Container) (*HeroBand, error) {
	themeFonts()
	h := &HeroBand{}
	cw, err := walk.NewCustomWidget(parent, 0, func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в HeroBand.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return h.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	cw.SetInvalidatesOnResize(true)
	h.CustomWidget = cw
	return h, nil
}

func (h *HeroBand) paint(canvas *walk.Canvas) error {
	b := h.ClientBoundsPixels()
	w, hh := b.Width, b.Height
	if w < S(40) || hh < S(30) {
		return nil
	}

	if plate := h.plate(w, hh); plate != nil {
		_ = canvas.DrawImageStretchedPixels(plate, walk.Rectangle{X: 0, Y: 0, Width: w, Height: hh})
	}

	logoSize := S(52)
	lx := S(22)
	ly := (hh - logoSize) / 2
	if bmp := logoBitmap(); bmp != nil {
		_ = canvas.DrawImageStretchedPixels(bmp, walk.Rectangle{X: lx, Y: ly, Width: logoSize, Height: logoSize})
	}
	textX := lx + logoSize + S(14)
	tw := w - textX - S(14)
	if tw < 40 {
		return nil
	}

	if fHeroTitle != nil {
		r := walk.Rectangle{X: textX, Y: hh/2 - S(33), Width: tw, Height: S(30)}
		_ = canvas.DrawTextPixels("JB VPN", fHeroTitle, walk.Color(colText), r,
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}
	if fHeroSub != nil {
		r := walk.Rectangle{X: textX, Y: hh/2 - S(2), Width: tw, Height: S(18)}
		_ = canvas.DrawTextPixels("VPN для Windows · jbvpn.ru", fHeroSub, walk.Color(colMuted), r,
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}
	if fBadge != nil {
		r := walk.Rectangle{X: textX, Y: hh/2 + S(16), Width: tw, Height: S(16)}
		_ = canvas.DrawTextPixels("VLESS + Reality · Xray 26.10.21", fBadge, walk.Color(colDim), r,
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}
	return nil
}

// plate рисует фон полосы: вертикальный градиент, два мягких свечения и
// тонкую акцентную линию снизу. Растр кэшируется по размеру.
func (h *HeroBand) plate(w, hh int) *walk.Bitmap {
	h.mu.Lock()
	if h.raster != nil && h.rw == w && h.rh == hh {
		bm := h.raster
		h.mu.Unlock()
		return bm
	}
	h.mu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, w, hh))
	tr, tg, tb := rgbParts(colBgTop)
	br, bg2, bb := rgbParts(colBgBottom)
	fw, fh := float64(w), float64(hh)

	g1x, g1y, g1r := 0.10*fw, -0.25*fh, 0.85*fw
	g2x, g2y, g2r := 1.05*fw, 0.35*fh, 0.75*fw

	for y := 0; y < hh; y++ {
		py := float64(y) + 0.5
		t := py / fh
		baseR := tr + (br-tr)*t
		baseG := tg + (bg2-tg)*t
		baseB := tb + (bb-tb)*t
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			r, g, b := baseR, baseG, baseB

			if d := math.Hypot(px-g1x, py-g1y) / g1r; d < 1 {
				a := 0.22 * (1 - d) * (1 - d)
				r += (0.43 - r) * a
				g += (0.91 - g) * a
				b += (0.72 - b) * a
			}
			if d := math.Hypot(px-g2x, py-g2y) / g2r; d < 1 {
				a := 0.20 * (1 - d) * (1 - d)
				r += (0.59 - r) * a
				g += (0.31 - g) * a
				b += (1.00 - b) * a
			}
			if y == hh-1 {
				ar, ag, ab := accentGradient(px / fw)
				const k = 0.55
				r = baseR + (ar-baseR)*k
				g = baseG + (ag-baseG)*k
				b = baseB + (ab-baseB)*k
			}

			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b, 0, 1)*255 + 0.5)
			img.Pix[i+3] = 255
		}
	}

	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}

	h.mu.Lock()
	old := h.raster
	h.raster, h.rw, h.rh = bm, w, hh
	h.mu.Unlock()
	if old != nil {
		old.Dispose()
	}
	return bm
}

// ---------- подложка под виджеты ----------

// bgBase — цвет окна-градиента на высоте y при высоте клиентской области
// total. Виджеты рисуют им непрозрачную подложку: у CustomWidget собственный
// белый фон, поэтому полупрозрачные растр-плашки на нём дают белые пятна.
func bgBase(y, total float64) (float64, float64, float64) {
	if total <= 0 {
		total = 760
	}
	t := clampF(y/total, 0, 1)
	tr, tg, tb := rgbParts(walk.Color(colBgTop))
	br, bg2, bb := rgbParts(walk.Color(colBgBottom))
	return tr + (br-tr)*t, tg + (bg2-tg)*t, tb + (bb-tb)*t
}

// widgetBase — цвет подложки для виджета по его положению в окне.
func widgetBase(w walk.Widget) (float64, float64, float64) {
	y := 0
	total := 760.0
	cur := w
	for cur != nil {
		y += cur.Bounds().Y
		par := cur.Parent()
		if par == nil {
			break
		}
		// высота клиентской области верхнего контейнера — она же высота окна
		if cb := par.ClientBoundsPixels(); cb.Height > 0 {
			total = float64(cb.Height)
		}
		nxt, ok := par.(walk.Widget)
		if !ok {
			break
		}
		cur = nxt
	}
	return bgBase(float64(y), total)
}

func baseKey(r, g, b float64) uint32 {
	return uint32(clampF(r, 0, 1)*255+0.5)<<16 | uint32(clampF(g, 0, 1)*255+0.5)<<8 | uint32(clampF(b, 0, 1)*255+0.5)
}

func baseRGB(k uint32) (float64, float64, float64) {
	return float64(k>>16&0xff) / 255, float64(k>>8&0xff) / 255, float64(k&0xff) / 255
}

// ---------- брендовая кнопка ----------

const (
	BtnPrimary = iota // градиент мята→циан, тёмный текст
	BtnGhost          // прозрачная с тонкой рамкой
)

type BtnKey struct {
	w, h     int
	kind     int
	hot      bool
	down     bool
	disabled bool
	base     uint32
	phase    int // шаг «бегущего огонька» 0..cometSteps-1, -1 — без анимации
}

var (
	btnMu     sync.Mutex
	btnPlates = map[BtnKey]*walk.Bitmap{}
	btnOrder  []BtnKey
)

// BrandButton — плоская кнопка в стиле бренда: без системной 3D-рамки, со
// скруглением, градиентом и подсветкой при наведении.
type BrandButton struct {
	*walk.CustomWidget
	mu          sync.Mutex
	text        string
	kind        int
	hot         bool
	down        bool
	onClick     func()
	watch       bool
	watchCursor func()
	anim        bool
	phase       int
}

func NewBrandButton(parent walk.Container, text string, kind int) (*BrandButton, error) {
	themeFonts()
	b := &BrandButton{text: text, kind: kind}
	cw, err := walk.NewCustomWidget(parent, 0, func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в BrandButton.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return b.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	b.CustomWidget = cw

	// walk не публикует MouseLeave: пока курсор числится «над кнопкой»,
	// отдельная горутина раз в 250 мс проверяет его положение и снимает
	// подсветку, когда он ушёл. InvalidateRect безопасен из другого потока.
	b.watchCursor = func() {
		b.mu.Lock()
		if b.watch {
			b.mu.Unlock()
			return
		}
		b.watch = true
		b.mu.Unlock()
		go func() {
			for {
				time.Sleep(250 * time.Millisecond)
				hwnd := cw.Handle()
				if hwnd == 0 {
					return
				}
				b.mu.Lock()
				active := b.hot || b.down
				b.mu.Unlock()
				if !active {
					b.mu.Lock()
					b.watch = false
					b.mu.Unlock()
					return
				}
				if cursorInside(hwnd) {
					continue
				}
				b.mu.Lock()
				b.hot, b.down, b.watch = false, false, false
				b.mu.Unlock()
				_ = cw.Invalidate()
				return
			}
		}()
	}

	setHot := func(v bool) {
		b.mu.Lock()
		changed := b.hot != v
		b.hot = v
		b.mu.Unlock()
		if changed {
			_ = cw.Invalidate()
		}
		if v {
			b.watchCursor()
		}
	}

	cw.MouseMove().Attach(func(x, y int, button walk.MouseButton) { setHot(true) })
	cw.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button != walk.LeftButton {
			return
		}
		setHot(true)
		b.mu.Lock()
		b.down = true
		b.mu.Unlock()
		_ = cw.Invalidate()
	})
	cw.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		b.mu.Lock()
		was := b.down
		b.down = false
		b.mu.Unlock()
		_ = cw.Invalidate()
		if was && button == walk.LeftButton && b.onClick != nil {
			b.onClick()
		}
	})
	return b, nil
}

func (b *BrandButton) SetOnClick(fn func()) { b.onClick = fn }

// SetAnim включает «бегущий огонёк» по кромке кнопки: раз в 45 мс шаг фазы
// и перерисовка. Плитки кадров кешируются, поэтому нагрузка минимальна.
func (b *BrandButton) SetAnim(on bool) {
	b.mu.Lock()
	if b.anim == on {
		b.mu.Unlock()
		return
	}
	b.anim = on
	b.mu.Unlock()
	if !on {
		_ = b.Invalidate()
		return
	}
	go func() {
		t := time.NewTicker(45 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			if b.Handle() == 0 {
				return
			}
			b.mu.Lock()
			active := b.anim
			if active {
				b.phase = (b.phase + 1) % cometSteps
			}
			b.mu.Unlock()
			if !active {
				return
			}
			_ = b.Invalidate()
		}
	}()
}

func (b *BrandButton) SetText(text string) {
	b.mu.Lock()
	b.text = text
	b.mu.Unlock()
	_ = b.Invalidate()
}

func (b *BrandButton) paint(canvas *walk.Canvas) error {
	bnd := b.ClientBoundsPixels()
	w, h := bnd.Width, bnd.Height
	if w < 16 || h < 10 {
		return nil
	}

	b.mu.Lock()
	text, kind, hot, down, phase, anim := b.text, b.kind, b.hot, b.down, b.phase, b.anim
	b.mu.Unlock()

	ph := -1
	if anim {
		ph = phase
	}
	key := BtnKey{w: w, h: h, kind: kind, hot: hot, down: down, disabled: !b.Enabled(),
		base: baseKey(widgetBase(b)), phase: ph}
	if plate := btnPlate(key); plate != nil {
		_ = canvas.DrawImageStretchedPixels(plate, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
	}

	if fBtn == nil {
		return nil
	}
	tc := walk.Color(colOnAccent)
	if kind == BtnGhost {
		tc = walk.Color(colText)
		if hot && b.Enabled() {
			tc = walk.Color(colMint)
		}
	}
	if !b.Enabled() {
		tc = walk.Color(colDim)
	}
	_ = canvas.DrawTextPixels(text, fBtn, tc, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h},
		walk.TextCenter|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	return nil
}

func btnPlate(key BtnKey) *walk.Bitmap {
	btnMu.Lock()
	if bm, ok := btnPlates[key]; ok {
		btnMu.Unlock()
		return bm
	}
	btnMu.Unlock()

	bm, err := walk.NewBitmapFromImage(renderBtnPlate(key))
	if err != nil {
		return nil
	}

	btnMu.Lock()
	defer btnMu.Unlock()
	if old, ok := btnPlates[key]; ok {
		bm.Dispose()
		return old
	}
	btnPlates[key] = bm
	btnOrder = append(btnOrder, key)
	for len(btnOrder) > 80 {
		k := btnOrder[0]
		btnOrder = btnOrder[1:]
		if ob, ok := btnPlates[k]; ok && k != key {
			delete(btnPlates, k)
			ob.Dispose()
		}
	}
	return bm
}

// cometSteps — число кадров «бегущего огонька» по периметру кнопки.
const cometSteps = 36

func renderBtnPlate(k BtnKey) *image.RGBA {
	w, h := k.w, k.h
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	cx, cy := fw/2, fh/2
	bR, bG, bB := baseRGB(k.base)

	// Отступ от края виджета: в нём живёт неоновое свечение. Без отступа
	// свечение обрезалось бы краем и углы выглядели бы белыми прямоугольниками.
	inset := float64(S(5))
	if inset > fh/2-4 {
		inset = math.Max(0, fh/2-4)
	}
	hw, hh := fw/2-inset, fh/2-inset
	radius := math.Min(hh, float64(S(10)))
	if k.kind == BtnPrimary {
		radius = math.Min(hh, float64(S(18)))
	}
	const edge = 0.9

	// Мягкий ореол вокруг всей кнопки: он же убирает «белые углы», потому что
	// каждый пиксель плитки заведомо непрозрачный и считается от цвета фона.
	glowA := 0.30
	if k.kind == BtnPrimary {
		glowA = 0.55
	}
	if k.hot {
		glowA *= 1.35
	}
	if k.disabled {
		glowA *= 0.35
	}

	phase := -1.0
	if k.phase >= 0 {
		phase = float64(k.phase%cometSteps) / cometSteps * 2 * math.Pi
	}
	meanR := (hw + hh) / 2
	// Огонёк должен быть компактным: иначе свет «размазывается» по всему
	// периметру и движение не видно.
	cometSigma := math.Min(math.Max(meanR*0.16, float64(S(9))), float64(S(24)))
	tailSigma := cometSigma * 0.85

	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			t := px / fw

			// Начинаем с непрозрачного фона: так не бывает прозрачных углов,
			// сквозь которые раньше просвечивал белый фон CustomWidget.
			r, g, b := bR, bG, bB
			a := 1.0

			ar, ag, ab := accentGradient(t) // цвет акцента в этой точке
			d := sdRound(px, py, cx, cy, hw, hh, radius)

			// --- свечение вокруг формы ---
			if d > 0 {
				gA := glowA * math.Exp(-d/math.Max(2.2, float64(S(4))))
				if gA > 0.004 {
					r += (ar - r) * gA
					g += (ag - g) * gA
					b += (ab - b) * gA
				}
			}

			// --- сама форма ---
			if d < 0.5 {
				cover := clampF(0.5-d, 0, 1)
				if k.kind == BtnPrimary {
					vt := 0.12 * (1 - py/fh) // объём: сверху светлее
					fr := ar + (1-ar)*vt*0.35
					fg := ag + (1-ag)*vt*0.35
					fb := ab + (1-ab)*vt*0.35
					k2 := 1.0
					switch {
					case k.disabled:
						k2 = 0.55
					case k.down:
						k2 = 0.86
					case k.hot:
						k2 = 1.08
					}
					fr, fg, fb = shade(fr, k2), shade(fg, k2), shade(fb, k2)
					// лёгкая дымка снизу — кнопка не выглядит плоской плашкой
					fr *= 1 - 0.10*(py/fh)
					fg *= 1 - 0.06*(py/fh)
					fb *= 1 - 0.02*(py/fh)
					r = r*(1-cover) + fr*cover
					g = g*(1-cover) + fg*cover
					b = b*(1-cover) + fb*cover
				} else {
					// призрачная кнопка: тонкая заливка + рамка
					fill := 0.045
					switch {
					case k.disabled:
						fill = 0.02
					case k.down:
						fill = 0.11
					case k.hot:
						fill = 0.09
					}
					r += (0.92 - r) * fill * cover
					g += (0.96 - g) * fill * cover
					b += (1.00 - b) * fill * cover
				}
			}

			// --- неоновая кромка ---
			if line := clampF(edge-math.Abs(d), 0, 1); line > 0 {
				var lr, lg, lb, la float64
				switch {
				case k.disabled:
					lr, lg, lb, la = bR, bG, bB, 0.0
				case k.kind == BtnPrimary:
					// светлая мятно-циановая кромка: «неон» по контуру
					lr, lg, lb = 1, 1, 1
					la = 0.65 * line
				default:
					lr, lg, lb = ar, ag, ab
					la = 0.35 * line
					if k.hot {
						la = 0.85 * line
					}
				}
				if la > 0 {
					r = r*(1-la) + lr*la
					g = g*(1-la) + lg*la
					b = b*(1-la) + lb*la
				}
			}

			// --- бегущий огонёк по краю ---
			if phase >= 0 {
				band := math.Abs(d)
				if band < float64(S(9)) {
					ang := math.Atan2(py-cy, px-cx)
					diff := math.Abs(math.Remainder(ang-phase, 2*math.Pi))
					arc := diff * math.Max(meanR, 4)
					head := math.Exp(-(arc * arc) / (2 * cometSigma * cometSigma))
					tail := math.Exp(-(arc * arc) / (2 * tailSigma * tailSigma))
					fade := clampF(1-band/float64(S(9)), 0, 1)
					core := math.Exp(-(arc * arc) / (2 * (cometSigma * 0.32) * (cometSigma * 0.32)))
					inten := (head*0.9 + tail*0.55 + core*0.9) * fade
					if inten > 0.003 {
						// ядро — почти белое, шлейф — цвета акцента
						mr := 1.0*core + ar*tail*0.6 + 0.35*head
						mg := 1.0*core + ag*tail*0.6 + 0.40*head
						mb := 1.0*core + ab*tail*0.6 + 0.45*head
						k3 := clampF(inten*1.25, 0, 1)
						r += (mr - r) * k3
						g += (mg - g) * k3
						b += (mb - b) * k3
					}
				}
			}

			// нажатие: лёгкое затемнение всей плитки
			if k.down {
				r *= 0.94
				g *= 0.94
				b *= 0.94
			}

			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(a*255 + 0.5)
		}
	}
	return img
}

// solidPlate — непрозрачная однотонная подложка (кэш по размеру и цвету).
// Нужна виджетам на walk.CustomWidget: у них свой белый фон.
type solidKey struct {
	w, h int
	base uint32
}

var (
	solidMu    sync.Mutex
	solidCache = map[solidKey]*walk.Bitmap{}
)

func solidPlate(w, h int, base uint32) *walk.Bitmap {
	key := solidKey{w: w, h: h, base: base}
	solidMu.Lock()
	if bm, ok := solidCache[key]; ok {
		solidMu.Unlock()
		return bm
	}
	solidMu.Unlock()

	r0, g0, b0 := baseRGB(base)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i+0] = byte(clampF(r0, 0, 1)*255 + 0.5)
		img.Pix[i+1] = byte(clampF(g0, 0, 1)*255 + 0.5)
		img.Pix[i+2] = byte(clampF(b0, 0, 1)*255 + 0.5)
		img.Pix[i+3] = 255
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	solidMu.Lock()
	if len(solidCache) > 64 {
		solidCache = map[solidKey]*walk.Bitmap{}
	}
	solidCache[key] = bm
	solidMu.Unlock()
	return bm
}

// ---------- чекбокс ----------

// NeonCheckBox — свой чекбокс: системный рисует чёрный текст, невидимый на
// тёмном фоне.
type NeonCheckBox struct {
	*walk.CustomWidget
	mu       sync.Mutex
	text     string
	checked  bool
	onChange func()
}

func NewNeonCheckBox(parent walk.Container, text string, checked bool) (*NeonCheckBox, error) {
	themeFonts()
	c := &NeonCheckBox{text: text, checked: checked}
	cw, err := walk.NewCustomWidget(parent, 0, func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в NeonCheckBox.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return c.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	c.CustomWidget = cw
	cw.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		if button != walk.LeftButton || !c.Enabled() {
			return
		}
		c.mu.Lock()
		c.checked = !c.checked
		c.mu.Unlock()
		_ = cw.Invalidate()
		if c.onChange != nil {
			c.onChange()
		}
	})
	return c, nil
}

func (c *NeonCheckBox) Checked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checked
}

func (c *NeonCheckBox) SetChecked(v bool) {
	c.mu.Lock()
	changed := c.checked != v
	c.checked = v
	c.mu.Unlock()
	if changed {
		_ = c.Invalidate()
	}
}

func (c *NeonCheckBox) SetOnChanged(fn func()) { c.onChange = fn }

func (c *NeonCheckBox) paint(canvas *walk.Canvas) error {
	b := c.ClientBoundsPixels()
	w, h := b.Width, b.Height
	if w < 20 || h < 14 {
		return nil
	}
	box := S(18)
	by := (h - box) / 2
	checked := c.Checked()
	base := baseKey(widgetBase(c))

	// У CustomWidget собственный белый фон: сначала закрываем его непрозрачной
	// подложкой, иначе вокруг чекбокса остаётся белый прямоугольник.
	if bg := solidPlate(w, h, base); bg != nil {
		_ = canvas.DrawImageStretchedPixels(bg, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
	}
	if plate := checkPlate(box, checked, base); plate != nil {
		_ = canvas.DrawImageStretchedPixels(plate, walk.Rectangle{X: 0, Y: by, Width: box, Height: box})
	}
	if checked && fCheckMark != nil {
		_ = canvas.DrawTextPixels("✓", fCheckMark, walk.Color(colOnAccent),
			walk.Rectangle{X: 0, Y: by - S(1), Width: box, Height: box},
			walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
	}

	if fCheck != nil {
		col := walk.Color(0x00D8C4C9) // #C9C4D8
		if !c.Enabled() {
			col = walk.Color(colMuted)
		}
		_ = canvas.DrawTextPixels(c.text, fCheck, col,
			walk.Rectangle{X: box + S(8), Y: 0, Width: w - box - S(8), Height: h},
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}
	return nil
}

type checkKey struct {
	size    int
	checked bool
	base    uint32
}

var (
	checkMu    sync.Mutex
	checkCache = map[checkKey]*walk.Bitmap{}
)

func checkPlate(size int, checked bool, base uint32) *walk.Bitmap {
	key := checkKey{size: size, checked: checked, base: base}
	bR, bG, bB := baseRGB(base)
	checkMu.Lock()
	if bm, ok := checkCache[key]; ok {
		checkMu.Unlock()
		return bm
	}
	checkMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, size, size))
	f := float64(size)
	cx, cy := f/2, f/2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			d := sdRound(px, py, cx, cy, f/2, f/2, 5)
			cover := clampF(0.5-d, 0, 1)
			if cover <= 0 {
				continue
			}
			var r, g, b, a float64
			if checked {
				r, g, b = accentGradient(px / f)
				a = cover
				if line := clampF(0.7-math.Abs(d), 0, 1); line > 0 {
					la := line * 0.55 * cover
					r = r*(1-la) + 1*la
					g = g*(1-la) + 1*la
					b = b*(1-la) + 1*la
				}
			} else {
				// Как у «призрачных» кнопок: холодная синеватая заливка и
				// мятно-циановая кромка. Белый тон убран — на тёмном фоне он
				// выглядел инородно.
				ar, ag, ab := accentGradient(px / f)
				fill := 0.055 * cover
				r, g, b = 0.92*fill+bR*(1-fill), 0.96*fill+bG*(1-fill), 1.00*fill+bB*(1-fill)
				a = 1
				if line := clampF(0.7-math.Abs(d), 0, 1); line > 0 {
					la := line * 0.42 * cover
					r = r*(1-la) + ar*la
					g = g*(1-la) + ag*la
					b = b*(1-la) + ab*la
				}
			}
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r*a+bR*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g*a+bG*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b*a+bB*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+3] = 255
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	checkMu.Lock()
	checkCache[key] = bm
	checkMu.Unlock()
	return bm
}

// FeatureCard — карточка преимуществ внизу экрана входа: три строки с
// мятными маркерами. Как и остальная тема, рисуется в память и выводится
// одним DrawImageStretchedPixels (без GDI-перьев).
type FeatureCard struct {
	*walk.CustomWidget
	mu     sync.Mutex
	raster *walk.Bitmap
	rw, rh int
	rbase  uint32
}

var featureRows = []string{
	"VLESS + Reality — трафик не отличается от обычного HTTPS",
	"Без логов и рекламы · оплата картой и СБП, тарифы на jbvpn.ru",
	"Windows 7–11 · до 3 устройств на аккаунт, один ключ",
}

func NewFeatureCard(parent walk.Container) (*FeatureCard, error) {
	themeFonts()
	f := &FeatureCard{}
	cw, err := walk.NewCustomWidget(parent, 0, func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в FeatureCard.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return f.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	cw.SetInvalidatesOnResize(true)
	f.CustomWidget = cw
	return f, nil
}

func (f *FeatureCard) paint(canvas *walk.Canvas) error {
	b := f.ClientBoundsPixels()
	w, hh := b.Width, b.Height
	if w < 80 || hh < 40 {
		return nil
	}

	if plate := f.plate(w, hh, baseKey(widgetBase(f))); plate != nil {
		_ = canvas.DrawImageStretchedPixels(plate, walk.Rectangle{X: 0, Y: 0, Width: w, Height: hh})
	}

	// Маркеры и текст рисуем поверх подложки: маркер — маленький растр.
	rows := len(featureRows)
	lineH := (hh - S(24)) / rows
	if lineH < S(14) {
		lineH = S(14)
	}
	dot := dotPlate()
	for i, s := range featureRows {
		cy := S(12) + i*lineH
		if dot != nil {
			_ = canvas.DrawImageStretchedPixels(dot, walk.Rectangle{X: S(16), Y: cy + lineH/2 - S(3), Width: S(6), Height: S(6)})
		}
		if fCheck != nil {
			r := walk.Rectangle{X: S(30), Y: cy - S(2), Width: w - S(46), Height: lineH}
			_ = canvas.DrawTextPixels(s, fCheck, walk.Color(colDim), r,
				walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
		}
	}
	return nil
}

func (f *FeatureCard) plate(w, hh int, base uint32) *walk.Bitmap {
	f.mu.Lock()
	if f.raster != nil && f.rw == w && f.rh == hh && f.rbase == base {
		bm := f.raster
		f.mu.Unlock()
		return bm
	}
	f.mu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, w, hh))
	fw, fh := float64(w), float64(hh)
	bR, bG, bB := baseRGB(base)
	for y := 0; y < hh; y++ {
		for x := 0; x < w; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			d := sdRound(px, py, fw/2, fh/2, fw/2, fh/2, 14)
			cover := clampF(0.5-d, 0, 1)
			if cover <= 0 {
				continue
			}
			a := 0.045 * cover
			vr, vg, vb := rgbParts(walk.Color(colViolet))
			r, g, b := vr, vg, vb
			if line := clampF(0.6-math.Abs(d), 0, 1); line > 0 {
				la := line * 0.22 * cover
				if na := la + a*(1-la); na > 0 {
					r = (1*la + r*a*(1-la)) / na
					g = (1*la + g*a*(1-la)) / na
					b = (1*la + b*a*(1-la)) / na
					a = na
				}
			}
			// лёгкий мятный отблеск в левом верхнем углу
			gx, gy := px/fw, py/fh
			glow := clampF(1-(gx*1.6+gy*1.2), 0, 1) * 0.07 * cover
			if glow > 0 {
				mr, mg, mb := rgbParts(walk.Color(colViolet))
				na := glow + a*(1-glow)
				if na > 0 {
					r = (mr*glow + r*a*(1-glow)) / na
					g = (mg*glow + g*a*(1-glow)) / na
					b = (mb*glow + b*a*(1-glow)) / na
					a = na
				}
			}
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r*a+bR*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g*a+bG*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b*a+bB*(1-a), 0, 1)*255 + 0.5)
			img.Pix[i+3] = 255
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.raster != nil {
		f.raster.Dispose()
	}
	f.raster = bm
	f.rw, f.rh, f.rbase = w, hh, base
	return bm
}

var (
	dotOnce sync.Once
	dotBmp  *walk.Bitmap
)

// dotPlate — мятная точка-маркер (6×6), одна на всё приложение.
func dotPlate() *walk.Bitmap {
	dotOnce.Do(func() {
		s := S(6)
		img := image.NewRGBA(image.Rect(0, 0, s, s))
		cr, cg, cb := rgbParts(walk.Color(colMint))
		for y := 0; y < s; y++ {
			for x := 0; x < s; x++ {
				px, py := float64(x)+0.5, float64(y)+0.5
				cover := clampF(0.5-sdRound(px, py, float64(s)/2, float64(s)/2, float64(s)/2, float64(s)/2, float64(s)/2), 0, 1)
				i := img.PixOffset(x, y)
				img.Pix[i+0] = byte(clampF(cr, 0, 1)*cover*255 + 0.5)
				img.Pix[i+1] = byte(clampF(cg, 0, 1)*cover*255 + 0.5)
				img.Pix[i+2] = byte(clampF(cb, 0, 1)*cover*255 + 0.5)
				img.Pix[i+3] = byte(cover*255 + 0.5)
			}
		}
		if bm, err := walk.NewBitmapFromImage(img); err == nil {
			dotBmp = bm
		}
	})
	return dotBmp
}

// Стилизация системных полей ввода под тёмную тему.
//
// walk сам обрабатывает WM_CTLCOLOREDIT: если у LineEdit задан фон-кисть,
// она возвращается Windows как кисть заливки клиентской области — поэтому
// поле становится тёмным без subclassing и без риска падения.
