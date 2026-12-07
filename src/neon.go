package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image/png"
	"runtime/debug"
	"sync"
	"time"

	"github.com/lxn/walk"

	"jbvpn/win/internal/powerart"
)

// ВАЖНО (1.5.3, подтверждено в 1.7.0): подложка, свечение, рамка и эмблема
// кнопки подключения рисуются в память (образ) и выводятся одним
// DrawImageStretchedPixels. GDI-перья не используются намеренно:
// walk.GradientBrush.logbrush() возвращает nil и win.ExtCreatePen(nil) роняет
// процесс с 0xc0000005 внутри gdi32
// (падение 1.5.2: NeonButton.paint -> DrawRoundedRectanglePixels -> ExtCreatePen).

//go:embed app_shield.png
var shieldPNG []byte

var (
	shieldOnce sync.Once
	shieldBmp  *walk.Bitmap
)

// shieldImage лениво декодирует встроенный неоновый щит для кнопки.
func shieldImage() *walk.Bitmap {
	shieldOnce.Do(func() {
		im, err := png.Decode(bytes.NewReader(shieldPNG))
		if err != nil {
			return
		}
		shieldBmp, _ = walk.NewBitmapFromImage(im)
	})
	return shieldBmp
}

// NeonButton — кнопка «Подключить/Отключить» в виде квадратной неоновой
// плитки: тёмный градиент, голубая неоновая рамка со свечением, в центре щит
// с монограммой JB. Во включённом состоянии свечение пульсирует, в выключенном
// плитка остаётся плоской и приглушённой. Рисуется целиком в память, поэтому
// одинаково выглядит на всех версиях Windows и не зависит от системной темы.
type NeonButton struct {
	*walk.CustomWidget

	mu      sync.Mutex
	text    string
	c1, c2  walk.Color
	pressed bool
	on      bool
	onClick func()
	font    *walk.Font
	anim    bool
	phase   int
}

// Плитка и эмблема кэшируются: они рисуются попиксельно на CPU, и без кэша
// анимация пульсации съедала бы процессор. Ключ включает размер в пикселях —
// при смене DPI кэш сбрасывается.
type plateKey struct {
	side    int
	on      bool
	pressed bool
	hover   bool
	step    int
}

type emblemKey struct {
	h    int
	on   bool
	step int
}

var (
	artMu        sync.Mutex
	plateCache   = map[plateKey]*walk.Bitmap{}
	emblemCache  = map[emblemKey]*walk.Bitmap{}
	cachedSide   int
	plateSteps   = 24
	plateTickerS = 55 * time.Millisecond
)

func rgba(a byte, c walk.Color) walk.Color {
	return walk.Color(uint32(a)<<24 | (uint32(c) & 0x00FFFFFF))
}

func NewNeonButton(parent walk.Container, text string) (*NeonButton, error) {
	b := &NeonButton{
		text: text,
		c1:   walk.RGB(110, 231, 183), // мятный акцент бренда jbvpn
		c2:   walk.RGB(0, 229, 255),   // голубой акцент бренда
	}
	cw, err := walk.NewCustomWidget(parent, 0, func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		// Перехват паники: любая ошибка отрисовки не должна убивать процесс.
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в NeonButton.paint: %v\n%s", r, debug.Stack()))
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

	if f, err := walk.NewFont("Segoe UI Semibold", PT(8), walk.FontBold); err == nil {
		b.font = f
	} else if f, err := walk.NewFont("Segoe UI", PT(8), walk.FontBold); err == nil {
		b.font = f
	}

	cw.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button != walk.LeftButton {
			return
		}
		b.mu.Lock()
		b.pressed = true
		b.mu.Unlock()
		_ = cw.Invalidate()
	})
	cw.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		b.mu.Lock()
		was := b.pressed
		b.pressed = false
		b.mu.Unlock()
		_ = cw.Invalidate()
		if was && button == walk.LeftButton && b.onClick != nil {
			b.onClick()
		}
	})
	return b, nil
}

// SetEnabled гасит плитку, пока идёт подключение: нажатие игнорируется.
func (b *NeonButton) SetEnabled(enabled bool) {
	if b.CustomWidget != nil {
		b.CustomWidget.SetEnabled(enabled)
		b.mu.Lock()
		if !enabled {
			b.pressed = false
		}
		b.mu.Unlock()
		_ = b.CustomWidget.Invalidate()
	}
}

func (b *NeonButton) SetOnClick(fn func()) { b.onClick = fn }

// SetOn переключает состояние плитки: выключено — плоский контур и приглушённый
// щит, включено — неоновая рамка, внутреннее свечение и плавная пульсация.
func (b *NeonButton) SetOn(on bool) {
	b.mu.Lock()
	same := b.on == on
	b.on = on
	b.mu.Unlock()
	if same || b.CustomWidget == nil {
		return
	}
	_ = b.CustomWidget.Invalidate()
}

// SetAnim запускает пульсацию свечения (видна только во включённом состоянии).
func (b *NeonButton) SetAnim(on bool) {
	b.mu.Lock()
	if b.anim == on {
		b.mu.Unlock()
		return
	}
	b.anim = on
	b.mu.Unlock()
	if !on {
		if b.CustomWidget != nil {
			_ = b.CustomWidget.Invalidate()
		}
		return
	}
	go func() {
		t := time.NewTicker(plateTickerS)
		defer t.Stop()
		for range t.C {
			if b.CustomWidget == nil || b.CustomWidget.Handle() == 0 {
				return
			}
			b.mu.Lock()
			active, lit := b.anim, b.on
			if active {
				b.phase = (b.phase + 1) % 240
			}
			b.mu.Unlock()
			if !active {
				return
			}
			// Перерисовываем только когда свечение реально меняется.
			if lit {
				_ = b.CustomWidget.Invalidate()
			}
		}
	}()
}

func (b *NeonButton) SetText(text string) {
	b.mu.Lock()
	b.text = text
	b.mu.Unlock()
	if b.CustomWidget != nil {
		_ = b.CustomWidget.Invalidate()
	}
}

// SetAccent оставлен для совместимости вызовов: палитра плитки фиксирована
// брендом, поэтому цвета только запоминаются.
func (b *NeonButton) SetAccent(c1, c2 walk.Color) {
	b.mu.Lock()
	b.c1, b.c2 = c1, c2
	b.mu.Unlock()
}

func bytef(v float64) byte {
	switch {
	case v <= 0:
		return 0
	case v >= 1:
		return 255
	}
	return byte(v*255 + 0.5)
}

// plateBitmap отдаёт готовый растр плитки из кэша (рисование попиксельно на
// CPU стоит миллисекунды, поэтому анимация берёт уже посчитанные кадры).
func (b *NeonButton) plateBitmap(side int, on, pressed bool, step int, br, bg, bb float64) *walk.Bitmap {
	key := plateKey{side: side, on: on, pressed: pressed, step: step}
	artMu.Lock()
	if cachedSide != side {
		plateCache = map[plateKey]*walk.Bitmap{}
		cachedSide = side
	}
	if bm, ok := plateCache[key]; ok {
		artMu.Unlock()
		return bm
	}
	artMu.Unlock()

	img := powerart.Plate(powerart.Opts{
		W: side, H: side,
		On: on, Pressed: pressed,
		Pulse: float64(step) / float64(plateSteps),
		Scale: uiScale,
		BaseR: br, BaseG: bg, BaseB: bb,
	})
	if img == nil {
		return nil
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}

	artMu.Lock()
	// Пока рисовали, размер мог смениться — кэш тогда уже другой.
	if cachedSide == side {
		plateCache[key] = bm
	}
	artMu.Unlock()
	return bm
}

// emblemBitmap — щит с монограммой JB; кэшируется по размеру и фазе.
func (b *NeonButton) emblemBitmap(h int, on bool, step int) *walk.Bitmap {
	if h < 8 {
		return nil
	}
	key := emblemKey{h: h, on: on, step: step}
	artMu.Lock()
	if bm, ok := emblemCache[key]; ok {
		artMu.Unlock()
		return bm
	}
	artMu.Unlock()

	img := powerart.Emblem(shieldPNG, h, on, float64(step)/float64(plateSteps))
	if img == nil {
		return nil
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	artMu.Lock()
	emblemCache[key] = bm
	artMu.Unlock()
	return bm
}

func (b *NeonButton) paint(canvas *walk.Canvas) error {
	bnd := b.ClientBoundsPixels()
	w, h := bnd.Width, bnd.Height
	if w < 32 || h < 32 {
		return nil
	}

	b.mu.Lock()
	text, pressed, on, anim, phase := b.text, b.pressed, b.on, b.anim, b.phase
	b.mu.Unlock()

	enabled := b.Enabled()
	lit := on && enabled

	side := h
	if side > w {
		side = w
	}
	x0 := (w - side) / 2

	// Фон панели под плиткой: плитка квадратная и центрируется, поля по бокам
	// закрашиваем цветом страницы.
	br, bgc, bb := widgetBase(b)
	if brush, err := walk.NewSolidColorBrush(walk.RGB(bytef(br), bytef(bgc), bytef(bb))); err == nil {
		_ = canvas.FillRectanglePixels(brush, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
		brush.Dispose()
	}

	step := 0
	if lit && anim {
		step = (phase * plateSteps / 240) % plateSteps
	}
	if pl := b.plateBitmap(side, lit, pressed, step, br, bgc, bb); pl != nil {
		_ = canvas.DrawImageStretchedPixels(pl, walk.Rectangle{X: x0, Y: 0, Width: side, Height: side})
	}

	// Эмблема сидит чуть выше центра: снизу остаётся место под подпись.
	eh := int(float64(side) * 0.60)
	if em := b.emblemBitmap(eh, lit, step); em != nil {
		if sz := em.Size(); sz.Width > 0 && sz.Height > 0 {
			ex := x0 + (side-sz.Width)/2
			ey := (side-sz.Height)/2 - side/14
			_ = canvas.DrawImageStretchedPixels(em, walk.Rectangle{X: ex, Y: ey, Width: sz.Width, Height: sz.Height})
		}
	}

	if b.font != nil && text != "" {
		col := walk.RGB(198, 211, 238)
		switch {
		case !enabled:
			col = walk.RGB(108, 116, 136)
		case lit:
			col = walk.RGB(238, 246, 255)
		}
		tr := walk.Rectangle{X: x0 + S(4), Y: side - S(30), Width: side - S(8), Height: S(20)}
		_ = canvas.DrawTextPixels(text, b.font, col, tr,
			walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
	}
	return nil
}
