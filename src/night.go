package main

import (
	"fmt"
	"image"
	"log"
	"math"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lxn/walk"

	"jbvpn/win/internal/powerart"
)

// Оформление «Ночной пульт»: тёмные карточки, круглый орб подключения с
// неоновым кольцом, список узлов и плитки-переключатели.
//
// Правило отрисовки то же, что в theme.go: ничего не рисуем GDI-перьями,
// кистями и GradientBrush — всё считается в память и выводится одним
// DrawImageStretchedPixels, текст — DrawTextPixels.

const (
	colViolet   = 0x00FF5C7C // #7C5CFF — фиолетовый акцент
	colCyanAcc  = 0x00EED322 // #22D3EE — циановый акцент
	colCardLine = 0x00342A22 // тонкая рамка карточки
)

// ---------- кеш растров карточек ----------

type cardKey struct {
	w, h  int
	base  uint32
	rad   int
	glow  uint32
	glowA int // 0..100
}

var (
	cardMu     sync.Mutex
	cardPlates = map[cardKey]*walk.Bitmap{}
)

// cardRaster рисует скруглённую карточку на фоне окна: подложка в цвет
// градиента (чтобы швы не были видны), лёгкая заливка «стекла», рамка 1px и
// необязательное свечение по кромке.
func cardRaster(w, h int, base uint32, radius float64, glow uint32, glowA float64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	br, bg, bb := baseRGB(base)
	gr, gg, gb := baseRGB(glow)
	fw, fh := float64(w), float64(h)
	cx, cy := fw/2, fh/2
	r := radius
	if r > math.Min(fw, fh)/2 {
		r = math.Min(fw, fh) / 2
	}

	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			d := sdRound(px, py, cx, cy, fw/2, fh/2, r)
			out := clampF(-d+0.5, 0, 1) // 1 внутри, 0 снаружи

			var cr, cg, cb float64
			if out > 0 {
				// «стекло»: 4.5% белого поверх подложки
				cr = br + (1-br)*0.045
				cg = bg + (1-bg)*0.045
				cb = bb + (1-bb)*0.045
				// верхняя половина чуть светлее — карточка «подсвечена сверху»
				hi := (1 - py/fh) * 0.035
				cr, cg, cb = cr+hi, cg+hi, cb+hi
				// рамка
				ln := math.Exp(-(d + 0.5) * (d + 0.5) / 1.6)
				cr = cr + (0.30-cr)*ln*0.55
				cg = cg + (0.36-cg)*ln*0.55
				cb = cb + (0.52-cb)*ln*0.55

				// свечение по кромке (для «активной» карточки)
				if glowA > 0 {
					g := math.Exp(-math.Abs(d+0.5) / (2.2 + 6*clampF(glowA, 0, 1)))
					cr = cr + (gr-cr)*g*glowA
					cg = cg + (gg-cg)*g*glowA
					cb = cb + (gb-cb)*g*glowA
				}
			}

			i := img.PixOffset(x, y)
			// GDI (AC_SRC_ALPHA) ждёт премноженный RGB: на сглаженной кромке
			// иначе получался светлый ободок.
			img.Pix[i+0] = byte(clampF(cr*out, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(cg*out, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(cb*out, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(out*255 + 0.5)
		}
	}
	return img
}

func cardPlate(key cardKey) *walk.Bitmap {
	cardMu.Lock()
	if bm, ok := cardPlates[key]; ok {
		cardMu.Unlock()
		return bm
	}
	cardMu.Unlock()
	img := cardRaster(key.w, key.h, key.base, float64(key.rad)/10, key.glow, float64(key.glowA)/100)
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	cardMu.Lock()
	cardPlates[key] = bm
	cardMu.Unlock()
	return bm
}

// drawCard кладёт карточку на канву. Возвращает прямоугольник содержимого
// (внутренние отступы уже учтены вызывающим).
func drawCard(canvas *walk.Canvas, wg walk.Widget, w, h int, radius int, glow uint32, glowA float64) {
	br, bg, bb := widgetBase(wg)
	key := cardKey{w: w, h: h, base: baseKey(br, bg, bb), rad: radius, glow: glow, glowA: int(glowA * 100)}
	if bm := cardPlate(key); bm != nil {
		_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
	}
}

// ---------- шрифты «Ночного пульта» ----------

var (
	nightFontsOnce sync.Once
	fNightPill     *walk.Font
	fNightTitle    *walk.Font
	fNightSub      *walk.Font
	fNightFact     *walk.Font
	fNodeName      *walk.Font
	fNodeSub       *walk.Font
	fNodeMS        *walk.Font
	fTileTitle     *walk.Font
	fTileSub       *walk.Font
	fNightCap      *walk.Font
)

func nightFonts() {
	nightFontsOnce.Do(func() {
		mk := func(family string, size int, bold bool) *walk.Font {
			st := walk.FontStyle(0)
			if bold {
				st = walk.FontBold
			}
			if f, err := walk.NewFont(family, size, st); err == nil {
				return f
			}
			return nil
		}
		fNightPill = mk("Segoe UI", PT(7), true)
		if fNightPill == nil {
			fNightPill = mk("Segoe UI", PT(7), false)
		}
		fNightTitle = mk("Segoe UI Semibold", PT(12), true)
		if fNightTitle == nil {
			fNightTitle = mk("Segoe UI", PT(12), true)
		}
		fNightSub = mk("Segoe UI", PT(8), false)
		fNightFact = mk("Segoe UI Semibold", PT(9), true)
		fNodeName = mk("Segoe UI Semibold", PT(10), true)
		if fNodeName == nil {
			fNodeName = mk("Segoe UI", PT(10), true)
		}
		fNodeSub = mk("Segoe UI", PT(8), false)
		fNodeMS = mk("Segoe UI Semibold", PT(9), true)
		if fNodeMS == nil {
			fNodeMS = mk("Segoe UI", PT(9), true)
		}
		fTileTitle = mk("Segoe UI Semibold", PT(9), true)
		if fTileTitle == nil {
			fTileTitle = mk("Segoe UI", PT(9), true)
		}
		fTileSub = mk("Segoe UI", PT(7), false)
		fNightCap = mk("Segoe UI", PT(7), true)
	})
}

// ---------- общие кнопочные события ----------

// widgetHot — подсветка при наведении без MouseLeave (walk его не шлёт):
// пока курсор считается «внутри», горутина раз в 250 мс проверяет его.
func widgetHot(cw *walk.CustomWidget, get func() (bool, bool), reset func()) {
	go func() {
		for {
			time.Sleep(250 * time.Millisecond)
			hwnd := cw.Handle()
			if hwnd == 0 {
				return
			}
			hot, down := get()
			if !hot && !down {
				return
			}
			if cursorInside(hwnd) {
				continue
			}
			reset()
			_ = cw.Invalidate()
			return
		}
	}()
}

// ---------- герой-карточка с орбом ----------

// NightHero — верхняя карточка: круглая кнопка подключения с неоновым
// кольцом, состояние и параметры сессии.
type NightHero struct {
	*walk.CustomWidget

	mu      sync.Mutex
	on      bool
	busy    bool
	title   string // крупная строка состояния
	sub     string // вторая строка (ключ, версия)
	fact    string // строка трафика
	tone    walk.Color
	hot     bool
	down    bool
	onClick func()
	anim    bool
	pulse   float64

	orbCache  *walk.Bitmap
	orbKey    orbKey
	lastPaint int64
}

type orbKey struct {
	side          int
	on, hot, down bool
	busy          bool
	pulseQ        int // фаза пульсации, квантованная
}

func NewNightHero(parent walk.Container) (*NightHero, error) {
	nightFonts()
	h := &NightHero{title: "Соединение выключено", tone: walk.Color(colMuted)}
	cw, err := walk.NewCustomWidgetPixels(parent, 0, func(canvas *walk.Canvas, _ walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в NightHero.paint: %v\n%s", r, debug.Stack()))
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
	h.CustomWidget = cw

	cw.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		h.mu.Lock()
		changed := !h.hot
		h.hot = true
		h.mu.Unlock()
		if changed {
			_ = cw.Invalidate()
			widgetHot(cw, func() (bool, bool) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.hot, h.down
			}, func() {
				h.mu.Lock()
				h.hot, h.down = false, false
				h.mu.Unlock()
			})
		}
	})
	cw.MouseDown().Attach(func(x, y int, b walk.MouseButton) {
		if b != walk.LeftButton || !h.inOrb(x, y) {
			return
		}
		h.mu.Lock()
		h.down = true
		h.mu.Unlock()
		_ = cw.Invalidate()
	})
	cw.MouseUp().Attach(func(x, y int, b walk.MouseButton) {
		h.mu.Lock()
		was := h.down
		h.down = false
		fn := h.onClick
		h.mu.Unlock()
		_ = cw.Invalidate()
		if was && b == walk.LeftButton && fn != nil {
			fn()
		}
	})
	return h, nil
}

// inOrb — попал ли клик в круг кнопки (а не просто в карточку).
func (h *NightHero) inOrb(x, y int) bool {
	b := h.ClientBoundsPixels()
	side := orbSide(b.Width, b.Height)
	cx := float64(b.Width-sorbPad(side)) - float64(side)/2
	_ = cx
	// орб прижат к левому верхнему углу карточки
	ox := float64(orbPad(side))
	oy := float64(b.Height)/2 - float64(side)/2
	dx := float64(x) - (ox + float64(side)/2)
	dy := float64(y) - (oy + float64(side)/2)
	return math.Hypot(dx, dy) <= float64(side)/2
}

func orbPad(side int) int  { return side * 8 / 100 }
func sorbPad(side int) int { return side * 8 / 100 }
func orbSide(w, h int) int {
	m := h - h*14/100
	if lim := w - w*30/100; m > lim {
		m = lim
	}
	if m < 40 {
		m = 40
	}
	return m
}

func (h *NightHero) SetOnClick(fn func()) { h.mu.Lock(); h.onClick = fn; h.mu.Unlock() }

// SetAnim включает медленную пульсацию ореола, когда туннель поднят.
func (h *NightHero) SetAnim(on bool) {
	h.mu.Lock()
	if h.anim == on {
		h.mu.Unlock()
		return
	}
	h.anim = on
	h.mu.Unlock()
	if !on {
		_ = h.Invalidate()
		return
	}
	go func() {
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			if h.Handle() == 0 {
				return
			}
			h.mu.Lock()
			active := h.anim
			if active {
				h.pulse = math.Mod(h.pulse+0.02, 1)
			}
			h.mu.Unlock()
			if !active {
				return
			}
			_ = h.Invalidate()
		}
	}()
}

func (h *NightHero) SetOn(on bool) {
	h.mu.Lock()
	ch := h.on != on
	h.on = on
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

func (h *NightHero) SetBusy(b bool) {
	h.mu.Lock()
	ch := h.busy != b
	h.busy = b
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

func (h *NightHero) SetText(t string) { h.SetStatusText(t) }

// SetStatusText задаёт крупную строку состояния (обратная совместимость с
// прежней кнопкой подключения, у которой тоже был SetText).
func (h *NightHero) SetStatusText(t string) {
	h.mu.Lock()
	ch := h.title != t
	h.title = t
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

// SetAccent сохранён ради совместимости: тон карточки задаётся SetTone.
func (h *NightHero) SetAccent(a, b walk.Color) {}

func (h *NightHero) SetTone(c walk.Color) {
	h.mu.Lock()
	ch := h.tone != c
	h.tone = c
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

func (h *NightHero) SetSub(s string) {
	h.mu.Lock()
	ch := h.sub != s
	h.sub = s
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

func (h *NightHero) SetFact(s string) {
	h.mu.Lock()
	ch := h.fact != s
	h.fact = s
	h.mu.Unlock()
	if ch {
		_ = h.Invalidate()
	}
}

func (h *NightHero) orb(side int, on, busy, hot, down bool, pulse float64) *walk.Bitmap {
	q := int(pulse * 20)
	h.mu.Lock()
	if h.orbCache != nil && h.orbKey == (orbKey{side, on, hot, down, busy, q}) {
		bm := h.orbCache
		h.mu.Unlock()
		return bm
	}
	h.mu.Unlock()

	img := powerart.Orb(powerart.OrbOpts{
		W: side, H: side, On: on, Busy: busy, Hover: hot, Pressed: down,
		Pulse: float64(q) / 20, Scale: uiScale,
	})
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	h.mu.Lock()
	old := h.orbCache
	h.orbCache = bm
	h.orbKey = orbKey{side, on, hot, down, busy, q}
	h.mu.Unlock()
	if old != nil {
		old.Dispose()
	}
	return bm
}

func (h *NightHero) paint(canvas *walk.Canvas) error {
	b := h.ClientBoundsPixels()
	w, hh := b.Width, b.Height
	if w < 40 || hh < 40 {
		return nil
	}
	h.mu.Lock()
	on, busy, hot, down, title, sub, fact, tone, pulse := h.on, h.busy, h.hot, h.down, h.title, h.sub, h.fact, h.tone, h.pulse
	h.mu.Unlock()

	// Карточка и орб рисуются одной готовой картинкой: так ореол кнопки
	// смешивается с карточкой в Go, а не в GDI — на экране ровно те цвета,
	// что получились при рендере, без «ступенек» и сюрпризов при альфе.
	// Неоновый ободок вокруг карточки убран: он засвечивал кнопку и мешал
	// читать «ЗАЩИЩЕНО». Состояние показывает сам орб и пилюля.
	glowA := 0.0
	side := orbSide(w, hh)
	br, bg, bb := widgetBase(h)
	key := heroKey{
		w: w, h: hh, rad: S(18) * 10, base: baseKey(br, bg, bb), glow: colViolet,
		glowA: int(glowA * 100), side: side, on: on, busy: busy, hot: hot,
		down: down, q: int(pulse * 20), scaleQ: int(uiScale * 100),
	}
	if bm := heroPlate(key); bm != nil {
		_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: 0, Y: 0, Width: w, Height: hh})
	}

	// Текстовая колонка справа.
	x0 := orbPad(side) + side + S(14)
	x1 := w - S(18)
	if x1-x0 < S(60) {
		x1 = w - S(8)
	}
	tw := x1 - x0

	// Пилюля состояния.
	pill := "ВЫКЛЮЧЕНО"
	switch {
	case busy && on:
		pill = "ПОДКЛЮЧЕНО"
	case busy:
		pill = "ПОДКЛЮЧЕНИЕ"
	case on:
		pill = "ЗАЩИЩЕНО"
	case tone == walk.Color(colDanger):
		pill = "ОШИБКА"
	case tone == walk.Color(colWarn):
		pill = "ВНИМАНИЕ"
	}
	pr, pg, pb := rgbParts(tone)
	pillH := S(18)
	pillW := S(8) + measureRough(pill, S(6)) + S(8)
	pillY := hh/2 - S(46)
	if pillY < S(12) {
		pillY = S(12)
	}
	if pb2 := pillPlate(pillW, pillH, br, bg, bb, byte(pr*255), byte(pg*255), byte(pb*255)); pb2 != nil {
		_ = canvas.DrawImageStretchedPixels(pb2, walk.Rectangle{X: x0, Y: pillY, Width: pillW, Height: pillH})
	}
	if fNightPill != nil {
		_ = canvas.DrawTextPixels(pill, fNightPill, pillInk(tone),
			walk.Rectangle{X: x0, Y: pillY, Width: pillW, Height: pillH},
			walk.TextCenter|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}

	// Заголовок.
	if fNightTitle != nil {
		_ = canvas.DrawTextPixels(title, fNightTitle, walk.Color(colText),
			walk.Rectangle{X: x0, Y: pillY + pillH + S(7), Width: tw, Height: S(22)},
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
	}
	// Вторая строка.
	if fNightSub != nil && sub != "" {
		_ = canvas.DrawTextPixels(sub, fNightSub, walk.Color(colMuted),
			walk.Rectangle{X: x0, Y: pillY + pillH + S(29), Width: tw, Height: S(16)},
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
	}
	// Строка трафика.
	if fNightFact != nil && fact != "" {
		_ = canvas.DrawTextPixels(fact, fNightFact, walk.Color(colMint),
			walk.Rectangle{X: x0, Y: pillY + pillH + S(48), Width: tw, Height: S(16)},
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
	}
	return nil
}

// measureRough — грубая оценка ширины строки для пилюли (без GDI-метрик).
func measureRough(s string, charW int) int {
	n := 0
	for range s {
		n++
	}
	if charW < 3 {
		charW = 5
	}
	return n * charW
}

var (
	pillMu     sync.Mutex
	pillPlates = map[[4]int]*walk.Bitmap{}
)

// pillPlate — плашка «пилюли» состояния.
//
// Полупрозрачные растры GDI выводит по-своему: альфа-канал теряется, и вместо
// лёгкой тонировки на экране появлялся непрозрачный светло-серый прямоугольник,
// на котором не было видно подписи «ВЫКЛЮЧЕНО». Поэтому тонировка заранее
// накладывается на цвет карточки (br/bg/bb), а сама плашка рисуется полностью
// непрозрачной — результат одинаков на любой Windows и при любом рендере.
func pillPlate(w, h int, br, bg, bb float64, r, g, b byte) *walk.Bitmap {
	if w < 2 || h < 2 {
		return nil
	}
	baseK := int(baseKey(br, bg, bb))
	k := [4]int{w, h, baseK, int(r)<<16 | int(g)<<8 | int(b)}
	pillMu.Lock()
	if bm, ok := pillPlates[k]; ok {
		pillMu.Unlock()
		return bm
	}
	pillMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	rr := fh / 2
	cr, cg, cb := float64(r)/255, float64(g)/255, float64(b)/255
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			d := sdRound(px, py, fw/2, fh/2, fw/2, fh/2, rr)
			cover := clampF(-d+0.5, 0, 1)
			if cover <= 0.002 {
				continue
			}
			// заливка 22% тона + более светлая кромка (до 62%)
			a := 0.22 * cover
			ln := math.Exp(-(d + 0.5) * (d + 0.5) / 1.2)
			a += 0.40 * ln * cover
			a = clampF(a, 0, 0.62)
			// смешиваем тон с фоном карточки сами: пиксель непрозрачный
			fr := br + (cr-br)*a
			fg := bg + (cg-bg)*a
			fb := bb + (cb-bb)*a
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(fr, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(fg, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(fb, 0, 1)*255 + 0.5)
			img.Pix[i+3] = 255
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	pillMu.Lock()
	pillPlates[k] = bm
	pillMu.Unlock()
	return bm
}

// pillInk — цвет подписи на плашке состояния: тон, осветлённый к белому.
// На тёмной тонированной заливке (см. pillPlate) чистый тон читается плохо —
// особенно приглушённый тон «выключено», — а осветлённый даёт контраст.
func pillInk(tone walk.Color) walk.Color {
	r, g, b := rgbParts(tone)
	const k = 0.55
	r, g, b = r+(1-r)*k, g+(1-g)*k, b+(1-b)*k
	return walk.Color(uint32(clampF(r, 0, 1)*255+0.5) |
		uint32(clampF(g, 0, 1)*255+0.5)<<8 |
		uint32(clampF(b, 0, 1)*255+0.5)<<16)
}

// ---------- список узлов ----------

// NodeRow — строка списка узлов.
type NodeRow struct {
	Name string
	Sub  string
	MS   int  // задержка, -1 — нет данных
	WS   bool // только через WS-резерв
	On   bool // узел доступен
}

// NodeList — карточка со списком узлов; клик выбирает узел.
type NodeList struct {
	*walk.CustomWidget

	mu     sync.Mutex
	rows   []NodeRow
	sel    int
	hot    int
	onPick func(int)
	cap    string
	hint   string
}

func NewNodeList(parent walk.Container) (*NodeList, error) {
	nightFonts()
	n := &NodeList{sel: 0, hot: -1, cap: "УЗЕЛ", hint: "SMART NODE"}
	cw, err := walk.NewCustomWidgetPixels(parent, 0, func(canvas *walk.Canvas, _ walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в NodeList.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return n.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	n.CustomWidget = cw

	rowAt := func(y int) int {
		b := cw.ClientBoundsPixels()
		top := S(28)
		rh := n.rowH(b.Height)
		if y < top || rh <= 0 {
			return -1
		}
		i := (y - top) / rh
		n.mu.Lock()
		defer n.mu.Unlock()
		if i < 0 || i >= len(n.rows) {
			return -1
		}
		return i
	}

	cw.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		i := rowAt(y)
		n.mu.Lock()
		ch := n.hot != i
		n.hot = i
		n.mu.Unlock()
		if ch {
			_ = cw.Invalidate()
		}
	})
	cw.MouseDown().Attach(func(x, y int, b walk.MouseButton) {
		if b != walk.LeftButton {
			return
		}
		i := rowAt(y)
		if i < 0 {
			return
		}
		n.mu.Lock()
		n.sel = i
		fn := n.onPick
		n.mu.Unlock()
		_ = cw.Invalidate()
		if fn != nil {
			fn(i)
		}
	})
	return n, nil
}

func (n *NodeList) rowH(h int) int {
	n.mu.Lock()
	cnt := len(n.rows)
	n.mu.Unlock()
	if cnt == 0 {
		return h - S(28)
	}
	avail := h - S(28) - S(8)
	rh := avail / cnt
	if rh > S(46) {
		rh = S(46)
	}
	return rh
}

func (n *NodeList) SetOnPick(fn func(int)) { n.mu.Lock(); n.onPick = fn; n.mu.Unlock() }

// SetRows обновляет список и подгоняет высоту виджета под число строк.
func (n *NodeList) SetRows(rows []NodeRow, sel int) {
	n.mu.Lock()
	n.rows = rows
	n.sel = sel
	cnt := len(rows)
	n.mu.Unlock()
	if cnt < 1 {
		cnt = 1
	}
	hh := S(28) + S(8) + cnt*S(44)
	_ = n.SetMinMaxSize(walk.Size{Width: S(0), Height: hh}, walk.Size{Width: S(0), Height: hh})
	_ = n.Invalidate()
}

func (n *NodeList) Sel() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sel
}

func (n *NodeList) SetHint(s string) {
	n.mu.Lock()
	n.hint = s
	n.mu.Unlock()
	_ = n.Invalidate()
}

func (n *NodeList) paint(canvas *walk.Canvas) error {
	b := n.ClientBoundsPixels()
	w, h := b.Width, b.Height
	if w < 40 || h < 30 {
		return nil
	}
	n.mu.Lock()
	rows := append([]NodeRow{}, n.rows...)
	sel, hot, cap, hint := n.sel, n.hot, n.cap, n.hint
	n.mu.Unlock()

	drawCard(canvas, n, w, h, S(16)*10, 0, 0)

	// Заголовок карточки.
	if fNightCap != nil {
		_ = canvas.DrawTextPixels(cap, fNightCap, walk.Color(colDim),
			walk.Rectangle{X: S(14), Y: 0, Width: w / 2, Height: S(28)},
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
		if hint != "" {
			_ = canvas.DrawTextPixels(hint, fNightCap, walk.Color(colMuted),
				walk.Rectangle{X: w / 2, Y: 0, Width: w/2 - S(14), Height: S(28)},
				walk.TextRight|walk.TextSingleLine|walk.TextVCenter|walk.TextNoPrefix)
		}
	}

	rh := n.rowH(h)
	top := S(28)
	if os.Getenv("JBVPN_BOUNDS") == "1" {
		log.Printf("NLPAINT w=%d h=%d rh=%d sel=%d rows=%d", w, h, rh, sel, len(rows))
	}
	for i, r := range rows {
		y := top + i*rh
		if y+rh > h {
			break
		}
		// фон строки: выбранная — фиолетовая заливка + рамка, наведение — светлее
		on := i == sel
		if on {
			// Выбранный узел: спокойная тёмная плашка и узкая фиолетовая
			// полоска слева. Раньше строка заливалась ярким акцентом и
			// выглядела как светлая полоса посреди тёмного списка.
			if bm := rowPlate(w-S(20), rh-S(4), 0x000000, 0.28, 0); bm != nil {
				_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: S(10), Y: y + S(2), Width: w - S(20), Height: rh - S(4)})
			}
			if bar := rowPlate(S(4), rh-S(12), packColor(colViolet), 1.0, 0); bar != nil {
				_ = canvas.DrawImageStretchedPixels(bar, walk.Rectangle{X: S(12), Y: y + S(6), Width: S(4), Height: rh - S(12)})
			}
		} else if i == hot {
			if bm := rowPlate(w-S(20), rh-S(4), 0x00FFFFFF, 0.06, 0); bm != nil {
				_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: S(10), Y: y + S(2), Width: w - S(20), Height: rh - S(4)})
			}
		}

		nameCol := walk.Color(colText)
		if !r.On {
			nameCol = walk.Color(colDim)
		}
		// точка-индикатор
		dot := walk.Color(colMint)
		switch {
		case !r.On:
			dot = walk.Color(colDim)
		case r.MS < 0:
			dot = walk.Color(colMuted)
		case r.MS > 600:
			dot = walk.Color(colDanger)
		case r.MS > 250:
			dot = walk.Color(colWarn)
		}
		if bm := dotSmall(S(6), dot); bm != nil {
			_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: S(22), Y: y + rh/2 - S(3), Width: S(6), Height: S(6)})
		}
		nameX := S(36)
		if fNodeName != nil {
			_ = canvas.DrawTextPixels(r.Name, fNodeName, nameCol,
				walk.Rectangle{X: nameX, Y: y, Width: w - nameX - S(84), Height: rh / 2},
				walk.TextLeft|walk.TextBottom|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
		}
		if fNodeSub != nil && r.Sub != "" {
			_ = canvas.DrawTextPixels(r.Sub, fNodeSub, walk.Color(colMuted),
				walk.Rectangle{X: nameX, Y: y + rh/2, Width: w - nameX - S(84), Height: rh / 2},
				walk.TextLeft|walk.TextTop|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
		}
		if fNodeMS != nil {
			ms := "—"
			if r.MS >= 0 {
				ms = fmt.Sprintf("%d мс", r.MS)
			}
			if r.WS {
				ms += " · WS"
			}
			_ = canvas.DrawTextPixels(ms, fNodeMS, dot,
				walk.Rectangle{X: w - S(84) - S(10), Y: y, Width: S(84), Height: rh},
				walk.TextRight|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
		}
	}
	return nil
}

var (
	rowMu     sync.Mutex
	rowPlates = map[[4]int]*walk.Bitmap{}
)

// rowPlate — подложка строки списка узлов.
func rowPlate(w, h int, color uint32, alpha, borderA float64) *walk.Bitmap {
	if w < 4 || h < 4 {
		return nil
	}
	k := [4]int{w, h, int(color), int(alpha*100)*1000 + int(borderA*1000)}
	rowMu.Lock()
	if bm, ok := rowPlates[k]; ok {
		rowMu.Unlock()
		return bm
	}
	rowMu.Unlock()

	img := rowRaster(w, h, color, alpha, borderA)
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	rowMu.Lock()
	rowPlates[k] = bm
	rowMu.Unlock()
	return bm
}

// rowRaster — та же подложка строки, но без кэша (проверка цветов).
func rowRaster(w, h int, color uint32, alpha, borderA float64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	cr, cg, cb := baseRGB(color)
	rad := fh * 0.34
	if m := math.Min(fw, fh) / 2; rad > m {
		rad = m // тонкие полоски иначе сворачиваются в ноль
	}
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			d := sdRound(px, py, fw/2, fh/2, fw/2, fh/2, rad)
			cover := clampF(-d+0.5, 0, 1)
			if cover <= 0.002 {
				continue
			}
			a := clampF(alpha*cover, 0, 1)
			if borderA > 0 {
				ln := math.Exp(-(d + 0.5) * (d + 0.5) / 1.1)
				a = clampF(a+borderA*ln*cover, 0, 1)
			}
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(cr*a, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(cg*a, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(cb*a, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(a*255 + 0.5)
		}
	}
	return img
}

// packColor переводит walk.Color (0x00BBGGRR) в упакованный RGB, который
// ожидают растровые помощники (baseRGB читает 0xRRGGBB).
func packColor(c walk.Color) uint32 {
	v := uint32(c)
	return (v&0xFF)<<16 | (v>>8&0xFF)<<8 | (v >> 16 & 0xFF)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

var (
	dotMu     sync.Mutex
	dotPlates = map[[2]int]*walk.Bitmap{}
)

// dotSmall — кружок-индикатор с неоновым ореолом.
func dotSmall(d int, c walk.Color) *walk.Bitmap {
	if d < 2 {
		return nil
	}
	k := [2]int{d, int(c)}
	dotMu.Lock()
	if bm, ok := dotPlates[k]; ok {
		dotMu.Unlock()
		return bm
	}
	dotMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, d, d))
	cr, cg, cb := rgbParts(c)
	fd := float64(d)
	for y := 0; y < d; y++ {
		for x := 0; x < d; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			dist := math.Hypot(px-fd/2, py-fd/2)
			ring := fd * 0.30
			a := clampF(ring+0.5-dist, 0, 1)
			gl := 0.35 * math.Exp(-math.Max(dist-ring, 0)/(fd*0.22))
			if a <= 0.01 && gl <= 0.01 {
				continue
			}
			tot := clampF(a+gl*(1-a), 0, 1)
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(cr*tot, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(cg*tot, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(cb*tot, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(tot*255 + 0.5)
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	dotMu.Lock()
	dotPlates[k] = bm
	dotMu.Unlock()
	return bm
}

// ---------- сегментированный переключатель режима ----------

// Segmented — переключатель из двух пунктов (TUN / прокси).
type Segmented struct {
	*walk.CustomWidget

	mu       sync.Mutex
	options  []string
	sel      int
	hot      int
	onChange func(int)
	disabled bool
}

func NewSegmented(parent walk.Container, options []string, sel int) (*Segmented, error) {
	nightFonts()
	s := &Segmented{options: options, sel: sel, hot: -1}
	cw, err := walk.NewCustomWidgetPixels(parent, 0, func(canvas *walk.Canvas, _ walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в Segmented.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return s.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	s.CustomWidget = cw

	idxAt := func(x, y int) int {
		b := cw.ClientBoundsPixels()
		s.mu.Lock()
		n := len(s.options)
		s.mu.Unlock()
		if n == 0 || x < 0 || x > b.Width {
			return -1
		}
		i := x * n / b.Width
		if i < 0 || i >= n {
			return -1
		}
		return i
	}
	cw.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		i := idxAt(x, y)
		s.mu.Lock()
		ch := s.hot != i
		s.hot = i
		dis := s.disabled
		s.mu.Unlock()
		if ch && !dis {
			_ = cw.Invalidate()
		}
	})
	cw.MouseDown().Attach(func(x, y int, b walk.MouseButton) {
		if b != walk.LeftButton {
			return
		}
		i := idxAt(x, y)
		s.mu.Lock()
		dis := s.disabled
		ch := i >= 0 && s.sel != i
		if ch {
			s.sel = i
		}
		fn := s.onChange
		s.mu.Unlock()
		if dis || i < 0 {
			return
		}
		_ = cw.Invalidate()
		if ch && fn != nil {
			fn(i)
		}
	})
	return s, nil
}

func (s *Segmented) SetOnChange(fn func(int)) { s.mu.Lock(); s.onChange = fn; s.mu.Unlock() }

func (s *Segmented) SetIndex(i int) {
	s.mu.Lock()
	ch := s.sel != i
	s.sel = i
	s.mu.Unlock()
	if ch {
		_ = s.Invalidate()
	}
}

func (s *Segmented) Index() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sel
}

func (s *Segmented) SetDisabled(d bool) {
	s.mu.Lock()
	ch := s.disabled != d
	s.disabled = d
	s.mu.Unlock()
	if ch {
		_ = s.Invalidate()
	}
}

func (s *Segmented) paint(canvas *walk.Canvas) error {
	b := s.ClientBoundsPixels()
	w, h := b.Width, b.Height
	if w < 40 || h < 12 {
		return nil
	}
	s.mu.Lock()
	opts := append([]string{}, s.options...)
	sel, hot, dis := s.sel, s.hot, s.disabled
	s.mu.Unlock()
	if len(opts) == 0 {
		return nil
	}

	// Дорожка — тёмная «впадина», без стеклянной карточки: раньше под
	// переключателем лежала светлая плашка, и блок выглядел белёсым.
	if bm := rowPlate(w, h, 0x00000000, 0.30, 0); bm != nil {
		_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
	}
	segW := w / len(opts)
	if sel >= 0 && sel < len(opts) {
		if bm := segPillPlate(segW-S(4), h-S(4), dis); bm != nil {
			_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: sel*segW + S(2), Y: S(2), Width: segW - S(4), Height: h - S(4)})
		}
	}
	for i, o := range opts {
		tc := walk.Color(colMuted)
		if i == sel {
			tc = walk.Color(colText)
		} else if i == hot && !dis {
			tc = walk.Color(colText)
		}
		if dis {
			tc = walk.Color(colDim)
		}
		if fNodeMS != nil {
			_ = canvas.DrawTextPixels(o, fNodeMS, tc,
				walk.Rectangle{X: i * segW, Y: 0, Width: segW, Height: h},
				walk.TextCenter|walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
		}
	}
	return nil
}

var (
	segMu     sync.Mutex
	segPlates = map[[3]int]*walk.Bitmap{}
)

// segPillPlate — «таблетка» выбранного пункта: непрозрачная тёмная
// плашка с фиолетовым оттенком и светлой кромкой. Непрозрачность важна:
// полупрозрачные растры GDI смешивает не так, как мы считаем в Go, и
// выбранный пункт уезжал в чужой цвет.
func segPillPlate(w, h int, dis bool) *walk.Bitmap {
	if w < 4 || h < 4 {
		return nil
	}
	k := [3]int{w, h, b2i(dis)}
	segMu.Lock()
	if bm, ok := segPlates[k]; ok {
		segMu.Unlock()
		return bm
	}
	segMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	br, bg, bb := 0.129, 0.114, 0.220 // #211D38 — тёмно-фиолетовая плашка
	if dis {
		br, bg, bb = 0.098, 0.106, 0.137
	}
	er, eg, eb := 0.290, 0.260, 0.470 // #4A4278 — кромка
	rad := fh * 0.34
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			d := sdRound(px, py, fw/2, fh/2, fw/2, fh/2, rad)
			cover := clampF(-d+0.5, 0, 1)
			if cover <= 0.002 {
				continue
			}
			ln := math.Exp(-(d + 0.5) * (d + 0.5) / 1.2)
			r := br + (er-br)*ln
			g := bg + (eg-bg)*ln
			b := bb + (eb-bb)*ln
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r*cover, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g*cover, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b*cover, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(cover*255 + 0.5)
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	segMu.Lock()
	segPlates[k] = bm
	segMu.Unlock()
	return bm
}

// ---------- плитка-переключатель (автозапуск) ----------

// ToggleTile — карточка с заголовком, подписью и переключателем.
type ToggleTile struct {
	*walk.CustomWidget

	mu       sync.Mutex
	title    string
	sub      string
	on       bool
	hot      bool
	disabled bool
	onChange func()
}

func NewToggleTile(parent walk.Container, title, sub string, on bool) (*ToggleTile, error) {
	nightFonts()
	t := &ToggleTile{title: title, sub: sub, on: on}
	cw, err := walk.NewCustomWidgetPixels(parent, 0, func(canvas *walk.Canvas, _ walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в ToggleTile.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return t.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	t.CustomWidget = cw

	cw.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		t.mu.Lock()
		ch := !t.hot
		t.hot = true
		t.mu.Unlock()
		if ch {
			_ = cw.Invalidate()
			widgetHot(cw, func() (bool, bool) {
				t.mu.Lock()
				defer t.mu.Unlock()
				return t.hot, false
			}, func() {
				t.mu.Lock()
				t.hot = false
				t.mu.Unlock()
			})
		}
	})
	cw.MouseUp().Attach(func(x, y int, b walk.MouseButton) {
		if b != walk.LeftButton {
			return
		}
		t.mu.Lock()
		dis := t.disabled
		t.on = !t.on
		fn := t.onChange
		on := t.on
		t.mu.Unlock()
		if dis {
			return
		}
		_ = cw.Invalidate()
		if fn != nil {
			fn()
		}
		_ = on
	})
	return t, nil
}

func (t *ToggleTile) Checked() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.on
}

func (t *ToggleTile) SetChecked(v bool) {
	t.mu.Lock()
	ch := t.on != v
	t.on = v
	t.mu.Unlock()
	if ch {
		_ = t.Invalidate()
	}
}

func (t *ToggleTile) SetSub(s string) {
	t.mu.Lock()
	ch := t.sub != s
	t.sub = s
	t.mu.Unlock()
	if ch {
		_ = t.Invalidate()
	}
}

func (t *ToggleTile) SetOnChanged(fn func()) { t.mu.Lock(); t.onChange = fn; t.mu.Unlock() }

func (t *ToggleTile) SetDisabled(d bool) {
	t.mu.Lock()
	ch := t.disabled != d
	t.disabled = d
	t.mu.Unlock()
	if ch {
		_ = t.Invalidate()
	}
}

func (t *ToggleTile) paint(canvas *walk.Canvas) error {
	b := t.ClientBoundsPixels()
	w, h := b.Width, b.Height
	if w < 30 || h < 24 {
		return nil
	}
	t.mu.Lock()
	title, sub, on, hot, dis := t.title, t.sub, t.on, t.hot, t.disabled
	t.mu.Unlock()

	gl := 0.0
	if on {
		gl = 0.20
	}
	drawCard(canvas, t, w, h, S(14)*10, colViolet, gl)

	tx := S(12)
	tw := w - S(12) - S(46)
	if fTileTitle != nil {
		_ = canvas.DrawTextPixels(title, fTileTitle, walk.Color(colText),
			walk.Rectangle{X: tx, Y: 0, Width: tw, Height: h/2 + S(2)},
			walk.TextLeft|walk.TextBottom|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
	}
	if fTileSub != nil && sub != "" {
		col := walk.Color(colMuted)
		if on {
			col = walk.Color(colMint)
		}
		_ = canvas.DrawTextPixels(sub, fTileSub, col,
			walk.Rectangle{X: tx, Y: h/2 - S(1), Width: tw, Height: h / 2},
			walk.TextLeft|walk.TextTop|walk.TextSingleLine|walk.TextNoPrefix|walk.TextEndEllipsis)
	}

	// переключатель
	swW := S(34)
	swH := S(18)
	swX := w - swW - S(12)
	swY := h/2 - swH/2
	if bm := switchPlate(swW, swH, on, hot, dis); bm != nil {
		_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: swX, Y: swY, Width: swW, Height: swH})
	}
	return nil
}

var (
	swMu     sync.Mutex
	swPlates = map[[4]int]*walk.Bitmap{}
)

// switchPlate — переключатель: серый выкл / фиолетово-циановый вкл с ореолом.
func switchPlate(w, h int, on, hot, dis bool) *walk.Bitmap {
	if w < 8 || h < 6 {
		return nil
	}
	k := [4]int{w, h, b2i(on)*2 + b2i(hot), b2i(dis)}
	swMu.Lock()
	if bm, ok := swPlates[k]; ok {
		swMu.Unlock()
		return bm
	}
	swMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	rad := fh / 2
	// «толщина» ореола выходит за границы дорожки — рисуем в пределах виджета
	vr, vg, vb := rgbParts(walk.Color(colViolet))
	cr, cg, cb := rgbParts(walk.Color(colCyanAcc))
	dim := 1.0
	if dis {
		dim = 0.4
	}
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			d := sdRound(px, py, fw/2, fh/2, fw/2, fh/2, rad)
			cover := clampF(-d+0.5, 0, 1)
			if cover <= 0.002 {
				continue
			}
			var r, g, b2 float64
			if on {
				t := clampF(px/fw, 0, 1)
				r = vr + (cr-vr)*t
				g = vg + (cg-vg)*t
				b2 = vb + (cb-vb)*t
				r, g, b2 = r*0.85, g*0.85, b2*0.85
			} else {
				r, g, b2 = 0.34, 0.38, 0.46
				if hot {
					r, g, b2 = 0.42, 0.47, 0.56
				}
			}
			a := clampF(0.90*cover*dim, 0, 1)
			// кромка светлее
			ln := math.Exp(-(d + 0.5) * (d + 0.5) / 1.2)
			r = r + (1-r)*ln*0.30
			g = g + (1-g)*ln*0.30
			b2 = b2 + (1-b2)*ln*0.30
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte(clampF(r*a, 0, 1)*255 + 0.5)
			img.Pix[i+1] = byte(clampF(g*a, 0, 1)*255 + 0.5)
			img.Pix[i+2] = byte(clampF(b2*a, 0, 1)*255 + 0.5)
			img.Pix[i+3] = byte(a*255 + 0.5)
		}
	}

	// ручка
	kr := fh/2 - 2
	kcx := fh/2 + 1
	if on {
		kcx = fw - fh/2 - 1
	}
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			dd := math.Hypot(px-kcx, py-fh/2)
			a := clampF(kr+0.5-dd, 0, 1)
			gl := 0.0
			if on {
				gl = 0.45 * math.Exp(-math.Max(dd-kr, 0)/1.6)
			}
			tot := a + gl*(1-a)
			if tot <= 0.01 {
				continue
			}
			i := img.PixOffset(x, y)
			// белая ручка; её ореол — цветом акцента. GDI ждёт премноженный
			// RGB, поэтому цвет пишем уже умноженным на итоговую альфу.
			if a > 0 {
				img.Pix[i+0] = byte(clampF(tot, 0, 1) * 255)
				img.Pix[i+1] = byte(clampF(tot, 0, 1) * 255)
				img.Pix[i+2] = byte(clampF(tot, 0, 1) * 255)
			} else {
				img.Pix[i+0] = byte(clampF(cr*gl, 0, 1) * 255)
				img.Pix[i+1] = byte(clampF(cg*gl, 0, 1) * 255)
				img.Pix[i+2] = byte(clampF(cb*gl, 0, 1) * 255)
			}
			img.Pix[i+3] = byte(clampF(math.Max(float64(img.Pix[i+3])/255, tot), 0, 1)*255 + 0.5)
		}
	}

	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	swMu.Lock()
	swPlates[k] = bm
	swMu.Unlock()
	return bm
}

// sortRowsByID не нужен, но полезен при отладке порядка узлов.
func sortRowsByID(rows []NodeRow) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
}

// ---------- склейка карточки героя и орба ----------

type heroKey struct {
	w, h, rad int
	base      uint32
	glow      uint32
	glowA     int
	side      int
	on        bool
	busy      bool
	hot       bool
	down      bool
	q         int
	scaleQ    int
}

var (
	heroMu     sync.Mutex
	heroPlates = map[heroKey]*walk.Bitmap{}
)

// heroPlate собирает карточку с орбом в одну картинку (кэш по параметрам).
func heroPlate(k heroKey) *walk.Bitmap {
	heroMu.Lock()
	if bm, ok := heroPlates[k]; ok {
		heroMu.Unlock()
		return bm
	}
	heroMu.Unlock()

	card := cardRaster(k.w, k.h, k.base, float64(k.rad)/10, k.glow, float64(k.glowA)/100)
	sc := float64(k.scaleQ) / 100
	if sc <= 0 {
		sc = 1
	}
	orb := powerart.Orb(powerart.OrbOpts{
		W: k.side, H: k.side, On: k.on, Busy: k.busy, Hover: k.hot,
		Pressed: k.down, Pulse: float64(k.q) / 20, Scale: sc,
	})
	blendOver(card, orb, orbPad(k.side), k.h/2-k.side/2)

	bm, err := walk.NewBitmapFromImage(card)
	if err != nil {
		return nil
	}
	heroMu.Lock()
	if len(heroPlates) > 96 {
		for key, old := range heroPlates {
			old.Dispose()
			delete(heroPlates, key)
		}
	}
	heroPlates[k] = bm
	heroMu.Unlock()
	return bm
}

// blendOver кладёт src поверх dst (обычный source-over, без премультипликации).
func blendOver(dst, src *image.RGBA, ox, oy int) {
	sb := src.Bounds()
	db := dst.Bounds()
	for y := 0; y < sb.Dy(); y++ {
		dy := oy + y
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for x := 0; x < sb.Dx(); x++ {
			dx := ox + x
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			si := src.PixOffset(x, y)
			sa := float64(src.Pix[si+3]) / 255
			if sa <= 0 {
				continue
			}
			di := dst.PixOffset(dx, dy)
			da := float64(dst.Pix[di+3]) / 255
			oa := sa + da*(1-sa)
			if oa <= 0 {
				continue
			}
			for c := 0; c < 3; c++ {
				sc2 := float64(src.Pix[si+c])
				dc := float64(dst.Pix[di+c])
				v := (sc2*sa + dc*da*(1-sa)) / oa
				dst.Pix[di+c] = byte(clampF(v, 0, 255) + 0.5)
			}
			dst.Pix[di+3] = byte(oa*255 + 0.5)
		}
	}
}

// ---------- мостик к App ----------

// setStatus показывает состояние туннеля на герой-карточке.
func (a *App) setStatus(text string, tone walk.Color) {
	if a.hero == nil {
		return
	}
	a.hero.SetStatusText(text)
	a.hero.SetTone(tone)
}

// setInfo — вторая строка карточки (ключ, версия ядра).
func (a *App) setInfo(s string) {
	if a.hero != nil {
		a.hero.SetSub(s)
	}
}

// setFact — строка трафика.
func (a *App) setFact(s string) {
	if a.hero != nil {
		a.hero.SetFact(s)
	}
}

// nodeSub — подпись узла в списке: протокол и количество клиентов.
func nodeSub(s Server) string {
	parts := []string{}
	if s.Protocol != "" {
		parts = append(parts, strings.ToUpper(s.Protocol))
	}
	if s.Kind != "" && !strings.EqualFold(s.Kind, s.Protocol) {
		parts = append(parts, s.Kind)
	}
	if s.Clients > 0 {
		parts = append(parts, fmt.Sprintf("%d клиентов", s.Clients))
	}
	if s.Primary {
		parts = append(parts, "основной")
	}
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " · "
		}
		out += p
	}
	return out
}
