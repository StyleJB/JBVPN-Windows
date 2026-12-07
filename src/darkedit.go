package main

// DarkEdit — поле ввода, нарисованное вручную в стиле сайта/Android.
//
// Почему свой контрол, а не системный EDIT: при включённых визуальных стилях
// Windows системный EDIT игнорирует кисть из WM_CTLCOLOREDIT и всегда заливает
// клиентскую часть белым, из-за чего на тёмной теме оставались белые
// прямоугольники. Здесь фон, рамка, текст, плейсхолдер и каретка рисуются сами
// (в память, как и остальная тема), а ввод обрабатывается подклассом окна.

import (
	"fmt"
	"image"
	"image/color"
	"log"
	"math"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

const (
	colInputBg     = 0x0021130D // #0D1321
	colInputBorder = 0x004D3022 // #22304D
	colInputFocus  = colViolet
	caretTimerID   = 1
)

// inputPlateKey — ключ кэша отрисованных подложек.
type inputPlateKey struct {
	w, h  int
	focus bool
	err   bool
}

var (
	inputPlateMu     sync.Mutex
	inputPlateCache  = make(map[inputPlateKey]*walk.Bitmap)
	inputPlateOrder  []inputPlateKey
	inputPlateMaxLen = 24
)

func inputPlate(k inputPlateKey) *walk.Bitmap {
	inputPlateMu.Lock()
	if bm, ok := inputPlateCache[k]; ok {
		inputPlateMu.Unlock()
		return bm
	}
	inputPlateMu.Unlock()

	bm, err := walk.NewBitmapFromImage(renderInputPlate(k))
	if err != nil {
		return nil
	}

	inputPlateMu.Lock()
	defer inputPlateMu.Unlock()
	if old, ok := inputPlateCache[k]; ok {
		bm.Dispose()
		return old
	}
	inputPlateCache[k] = bm
	inputPlateOrder = append(inputPlateOrder, k)
	for len(inputPlateOrder) > inputPlateMaxLen {
		ok := inputPlateOrder[0]
		inputPlateOrder = inputPlateOrder[1:]
		if ob, exists := inputPlateCache[ok]; exists && ok != k {
			delete(inputPlateCache, ok)
			ob.Dispose()
		}
	}
	return bm
}

func renderInputPlate(k inputPlateKey) *image.RGBA {
	w, h := k.w, k.h
	if w < 8 {
		w = 8
	}
	if h < 8 {
		h = 8
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	br, bgc, bb := rgbParts(walk.Color(colInputBg))
	bdr, bdg, bdb := rgbParts(walk.Color(colInputBorder))
	if k.focus {
		bdr, bdg, bdb = rgbParts(walk.Color(colInputFocus))
	}
	if k.err {
		bdr, bdg, bdb = rgbParts(walk.Color(colDanger))
	}
	borderA := 0.55
	if k.focus || k.err {
		borderA = 1.0
	}

	rad := float64(S(10))
	hw, hh := float64(w)/2, float64(h)/2
	cx, cy := hw, hh

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			// расстояние до скруглённого прямоугольника
			d := sdRound(px, py, cx, cy, hw, hh, rad)
			if d > 1.0 {
				continue
			}
			// альфа края (сглаживание)
			a := 1.0
			if d > 0 {
				a = 1.0 - d
			}
			// рамка толщиной ~1px
			edge := d > -1.2
			r, g, b := br, bgc, bb
			if edge {
				t := borderA
				r = br*(1-t) + bdr*t
				g = bgc*(1-t) + bdg*t
				b = bb*(1-t) + bdb*t
			}
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(clampF(r, 0, 1) * 255),
				G: uint8(clampF(g, 0, 1) * 255),
				B: uint8(clampF(b, 0, 1) * 255),
				A: uint8(clampF(a, 0, 1) * 255),
			})
		}
	}
	return img
}

// DarkEdit — см. комментарий в начале файла.
type DarkEdit struct {
	*walk.CustomWidget

	mu          sync.Mutex
	runes       []rune
	caret       int
	pw          bool
	placeholder string
	maxLen      int
	focused     bool
	caretOn     bool
	errState    bool
	onChanged   func()
	onSubmit    func()

	origProc uintptr
	prefixX  []int
	hwnd     win.HWND
	wcache   map[rune]int
}

var darkEditReg = struct {
	mu sync.Mutex
	m  map[win.HWND]*DarkEdit
}{m: make(map[win.HWND]*DarkEdit)}

func NewDarkEdit(parent walk.Container, placeholder string, password bool) (*DarkEdit, error) {
	themeFonts()
	d := &DarkEdit{placeholder: placeholder, pw: password, maxLen: 120, caretOn: true}
	cw, err := walk.NewCustomWidget(parent, uint(win.WS_TABSTOP), func(canvas *walk.Canvas, update walk.Rectangle) (err error) {
		defer func() {
			if r := recover(); r != nil {
				writeCrash(appDir(), fmt.Sprintf("panic в DarkEdit.paint: %v\n%s", r, debug.Stack()))
				err = nil
			}
		}()
		return d.paint(canvas)
	})
	// фон окна просвечивает сквозь скруглённые углы плиток
	cw.SetBackground(walk.NullBrush())
	if err != nil {
		return nil, err
	}
	d.CustomWidget = cw
	cw.SetPaintMode(walk.PaintNoErase)

	// Подкласс окна: нужен WM_CHAR/WM_KEYDOWN/WM_SETFOCUS — walk их
	// пользовательским виджетам не раздаёт.
	cw.Handle()
	darkEditReg.mu.Lock()
	darkEditReg.m[hwndOf(cw)] = d
	darkEditReg.mu.Unlock()
	d.hwnd = hwndOf(cw)
	d.origProc = win.SetWindowLongPtr(d.hwnd, win.GWLP_WNDPROC, syscall.NewCallback(darkEditProc))
	return d, nil
}

// debugDarkEdit включает подробный лог поля ввода (WM_CHAR, отрисовка).
const debugDarkEdit = false

func logDebug(format string, args ...interface{}) {
	if !debugDarkEdit {
		return
	}
	log.Printf("[darkedit] "+format, args...)
}

func hwndOf(w walk.Widget) win.HWND { return w.Handle() }

func darkEditProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	darkEditReg.mu.Lock()
	d := darkEditReg.m[hwnd]
	darkEditReg.mu.Unlock()
	if d == nil {
		return win.CallWindowProc(0, hwnd, msg, wParam, lParam)
	}
	handled, ret := d.onMessage(hwnd, msg, wParam, lParam)
	if handled {
		return ret
	}
	return win.CallWindowProc(d.origProc, hwnd, msg, wParam, lParam)
}

func (d *DarkEdit) onMessage(hwnd win.HWND, msg uint32, wParam, lParam uintptr) (bool, uintptr) {
	switch msg {
	case win.WM_GETDLGCODE:
		// WANTALLKEYS — иначе IsDialogMessage съедает Enter/Tab/Esc до нас.
		return true, win.DLGC_WANTALLKEYS | win.DLGC_WANTTAB | win.DLGC_WANTCHARS | win.DLGC_WANTARROWS

	case win.WM_CHAR:
		ch := rune(uint32(wParam))
		logDebug("WM_CHAR %d", int32(ch))
		if ch >= 32 && ch != 127 {
			d.insert(ch)
			return true, 0
		}
		// Backspace/Enter приходят и как WM_CHAR — их обрабатывает только
		// WM_KEYDOWN, иначе символ удаляется дважды за одно нажатие.
		return true, 0

	case win.WM_KEYDOWN:
		vk := int(uint32(wParam))
		logDebug("WM_KEYDOWN %d", vk)
		ctrl := uint16(win.GetKeyState(win.VK_CONTROL))&0x8000 != 0
		switch vk {
		case win.VK_LEFT:
			d.moveCaret(-1)
			return true, 0
		case win.VK_RIGHT:
			d.moveCaret(1)
			return true, 0
		case win.VK_HOME:
			d.setCaret(0)
			return true, 0
		case win.VK_END:
			d.mu.Lock()
			n := len(d.runes)
			d.mu.Unlock()
			d.setCaret(n)
			return true, 0
		case win.VK_DELETE:
			d.deleteForward()
			return true, 0
		case win.VK_BACK:
			d.backspace()
			return true, 0
		case win.VK_RETURN:
			d.mu.Lock()
			fn := d.onSubmit
			d.mu.Unlock()
			if fn != nil {
				fn()
			}
			return true, 0
		case win.VK_ESCAPE:
			_ = d.Invalidate()
			return false, 0
		case 0x56: // V
			if ctrl {
				if txt, err := walk.Clipboard().Text(); err == nil {
					d.insertString(txt)
				}
				return true, 0
			}
		case 0x43: // C
			if ctrl {
				_ = walk.Clipboard().SetText(d.Text())
				return true, 0
			}
		case 0x58: // X
			if ctrl {
				_ = walk.Clipboard().SetText(d.Text())
				d.SetText("")
				return true, 0
			}
		case win.VK_TAB:
			// Enter/Tab съедает IsDialogMessage из-за DLGC_WANTALLKEYS,
			// поэтому переход по Tab делаем сами.
			dir := 1
			if uint16(win.GetKeyState(win.VK_SHIFT))&0x8000 != 0 {
				dir = -1
			}
			d.moveFocus(dir)
			return true, 0
		}

	case win.WM_LBUTTONDOWN:
		logDebug("WM_LBUTTONDOWN %d,%d", int(int32(lParam)&0xFFFF), int(int32(lParam)>>16))
		win.SetFocus(hwnd)
		d.placeCaret(int(int32(lParam)&0xFFFF), int(int32(lParam)>>16))
		return true, 0

	case win.WM_SETFOCUS:
		d.mu.Lock()
		d.focused = true
		d.caretOn = true
		d.mu.Unlock()
		win.SetTimer(hwnd, caretTimerID, 530, 0)
		_ = d.Invalidate()
		return true, 0

	case win.WM_KILLFOCUS:
		logDebug("KILLFOCUS text=%q", d.Text())
		d.mu.Lock()
		d.focused = false
		d.mu.Unlock()
		win.KillTimer(hwnd, caretTimerID)
		_ = d.Invalidate()
		return true, 0

	case win.WM_TIMER:
		if wParam == caretTimerID {
			d.mu.Lock()
			d.caretOn = !d.caretOn
			d.mu.Unlock()
			_ = d.Invalidate()
			return true, 0
		}

	case win.WM_SETCURSOR:
		win.SetCursor(win.LoadCursor(0, syscall.StringToUTF16Ptr("#32513")))
		return true, 1
	}
	return false, 0
}

// ---------- данные ----------

func (d *DarkEdit) Text() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return string(d.runes)
}

func (d *DarkEdit) SetText(s string) {
	d.mu.Lock()
	d.runes = []rune(s)
	d.caret = len(d.runes)
	d.prefixX = nil
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) SetPassword(v bool) {
	d.mu.Lock()
	d.pw = v
	d.prefixX = nil
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) SetPlaceholder(s string) {
	d.mu.Lock()
	d.placeholder = s
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) SetMaxLength(n int) {
	d.mu.Lock()
	d.maxLen = n
	d.mu.Unlock()
}

// ErrState сообщает, помечено ли поле как ошибочное.
func (d *DarkEdit) ErrState() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.errState
}

func (d *DarkEdit) SetError(v bool) {
	d.mu.Lock()
	d.errState = v
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) SetOnChanged(fn func()) {
	d.mu.Lock()
	d.onChanged = fn
	d.mu.Unlock()
}

func (d *DarkEdit) SetOnSubmit(fn func()) {
	d.mu.Lock()
	d.onSubmit = fn
	d.mu.Unlock()
}

func (d *DarkEdit) Focus() { win.SetFocus(hwndOf(d)) }

func (d *DarkEdit) notifyChanged() {
	d.mu.Lock()
	fn := d.onChanged
	d.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (d *DarkEdit) insert(ch rune) { d.insertString(string(ch)) }

func (d *DarkEdit) insertString(s string) {
	d.mu.Lock()
	added := []rune(s)
	room := d.maxLen - len(d.runes)
	if room <= 0 {
		d.mu.Unlock()
		return
	}
	if len(added) > room {
		added = added[:room]
	}
	tail := append([]rune{}, d.runes[d.caret:]...)
	d.runes = append(append(d.runes[:d.caret], added...), tail...)
	d.caret += len(added)
	d.prefixX = nil
	d.mu.Unlock()
	logDebug("insert -> text=%q", d.Text())
	_ = d.Invalidate()
	d.notifyChanged()
}

func (d *DarkEdit) backspace() {
	d.mu.Lock()
	if d.caret == 0 {
		d.mu.Unlock()
		return
	}
	d.runes = append(d.runes[:d.caret-1], d.runes[d.caret:]...)
	d.caret--
	d.prefixX = nil
	d.mu.Unlock()
	_ = d.Invalidate()
	d.notifyChanged()
}

func (d *DarkEdit) deleteForward() {
	d.mu.Lock()
	if d.caret >= len(d.runes) {
		d.mu.Unlock()
		return
	}
	d.runes = append(d.runes[:d.caret], d.runes[d.caret+1:]...)
	d.prefixX = nil
	d.mu.Unlock()
	_ = d.Invalidate()
	d.notifyChanged()
}

func (d *DarkEdit) moveCaret(delta int) {
	d.mu.Lock()
	n := len(d.runes)
	c := d.caret + delta
	if c < 0 {
		c = 0
	}
	if c > n {
		c = n
	}
	d.caret = c
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) setCaret(pos int) {
	d.mu.Lock()
	if pos < 0 {
		pos = 0
	}
	if pos > len(d.runes) {
		pos = len(d.runes)
	}
	d.caret = pos
	d.mu.Unlock()
	_ = d.Invalidate()
}

func (d *DarkEdit) placeCaret(x, y int) {
	b := d.ClientBoundsPixels()
	if b.Height <= 0 {
		return
	}
	padX := S(12)
	target := x - padX + d.scrollOff(b.Width)

	d.mu.Lock()
	px := d.prefixX
	d.mu.Unlock()

	pos := 0
	for i, v := range px {
		if target >= v {
			pos = i + 1
		}
	}
	d.setCaret(pos)
}

func (d *DarkEdit) scrollOff(w int) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.scrollOffLocked(w)
}

func (d *DarkEdit) scrollOffLocked(w int) int {
	padX := S(12)
	avail := w - 2*padX
	if avail < 8 || d.caret >= len(d.prefixX) {
		if len(d.prefixX) == 0 || avail < 8 {
			return 0
		}
	}
	cx := 0
	if d.caret > 0 && d.caret-1 < len(d.prefixX) {
		cx = d.prefixX[d.caret-1]
	}
	off := cx - avail + S(2)
	if off < 0 {
		return 0
	}
	return off
}

// ---------- отрисовка ----------

func (d *DarkEdit) paint(canvas *walk.Canvas) error {
	b := d.ClientBoundsPixels()
	w, h := b.Width, b.Height
	if w < 8 || h < 8 {
		return nil
	}

	d.mu.Lock()
	pw := d.pw
	focused := d.focused
	caretOn := d.caretOn
	errState := d.errState
	ph := d.placeholder
	runes := append([]rune{}, d.runes...)
	caret := d.caret
	d.mu.Unlock()

	if bm := inputPlate(inputPlateKey{w: w, h: h, focus: focused, err: errState}); bm != nil {
		_ = canvas.DrawImageStretchedPixels(bm, walk.Rectangle{X: 0, Y: 0, Width: w, Height: h})
	}

	if fInput == nil {
		return nil
	}

	padX := S(12)
	avail := w - 2*padX
	if avail < 8 {
		return nil
	}

	shown := string(runes)
	if pw {
		shown = strings.Repeat("•", len(runes))
	}

	// ширины префиксов — для каретки и клика мышью
	prefix := make([]int, 0, len(shown))
	total := 0
	for _, ch := range []rune(shown) {
		total += d.runeWidth(ch)
		prefix = append(prefix, total)
	}
	d.mu.Lock()
	d.prefixX = prefix
	off := d.scrollOffLocked(w)
	d.mu.Unlock()

	textRect := walk.Rectangle{X: padX - off, Y: 0, Width: avail + off, Height: h}
	if len([]rune(shown)) == 0 {
		if ph != "" {
			_ = canvas.DrawTextPixels(ph, fInput, walk.Color(colMuted),
				walk.Rectangle{X: padX, Y: 0, Width: avail, Height: h},
				walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
		}
	} else {
		_ = canvas.DrawTextPixels(shown, fInput, walk.Color(colText), textRect,
			walk.TextVCenter|walk.TextSingleLine|walk.TextNoPrefix)
	}

	logDebug("paint w=%d h=%d shown=%d off=%d focus=%v caret=%d rect=%d", w, h, len([]rune(shown)), off, focused, caret, textRect.Width)
	if focused && caretOn {
		cx := padX
		if caret > 0 && caret-1 < len(prefix) {
			cx = padX + prefix[caret-1] - off
		}
		if cx >= padX-2 && cx <= w-padX+2 {
			ch := S(16)
			y0 := (h - ch) / 2
			brush, err := walk.NewSolidColorBrush(walk.Color(colCyan))
			if err == nil {
				_ = canvas.FillRectanglePixels(brush,
					walk.Rectangle{X: cx, Y: y0, Width: maxI(S(1), 1), Height: ch})
				brush.Dispose()
			}
		}
	}
	return nil
}

// runeWidth — точная ширина одного символа текущим шрифтом поля.
// Меряем через GetTextExtentPoint32 на DC окна с HFONT, который walk
// поставил контролу (WM_GETFONT): MeasureTextPixels в walk принудительно
// включает DT_WORDBREAK и возвращает ширину переданного прямоугольника,
// а не текста.
// moveFocus переводит фокус на соседний элемент с WS_TABSTOP.
// Поле обычно лежит в своём Composite-хосте, поэтому поднимаемся по
// предкам до первого контейнера, у которого больше одного фокусируемого
// потомка, и берём соседа в его списке детей.
func (d *DarkEdit) moveFocus(dir int) {
	var node walk.Widget = d
	for depth := 0; depth < 8; depth++ {
		parent := node.Parent()
		if parent == nil {
			return
		}
		var kids []walk.Widget
		for i := 0; i < parent.Children().Len(); i++ {
			w := parent.Children().At(i)
			if w == nil {
				continue
			}
			if firstTabStop(w) != 0 {
				kids = append(kids, w)
			}
		}
		self := -1
		for i, k := range kids {
			if k == node {
				self = i
				break
			}
		}
		if len(kids) > 1 && self >= 0 {
			next := kids[(self+dir+len(kids))%len(kids)]
			if h := firstTabStop(next); h != 0 {
				win.SetFocus(h)
				return
			}
		}
		w, ok := parent.(walk.Widget)
		if !ok {
			return
		}
		node = w
	}
}

// firstTabStop возвращает HWND первого элемента с WS_TABSTOP в поддереве.
func firstTabStop(w walk.Widget) win.HWND {
	if w == nil {
		return 0
	}
	if h := hwndOf(w); h != 0 {
		if win.GetWindowLong(h, win.GWL_STYLE)&win.WS_TABSTOP != 0 {
			return h
		}
	}
	if c, ok := w.(walk.Container); ok {
		for i := 0; i < c.Children().Len(); i++ {
			if h := firstTabStop(c.Children().At(i)); h != 0 {
				return h
			}
		}
	}
	return 0
}

func (d *DarkEdit) runeWidth(ch rune) int {
	d.mu.Lock()
	if w, ok := d.wcache[ch]; ok {
		d.mu.Unlock()
		return w
	}
	hwnd := d.hwnd
	d.mu.Unlock()

	w := 0
	if hwnd != 0 {
		hfont := win.HFONT(win.SendMessage(hwnd, win.WM_GETFONT, 0, 0))
		if hdc := win.GetDC(hwnd); hdc != 0 {
			var old win.HGDIOBJ
			if hfont != 0 {
				old = win.SelectObject(hdc, win.HGDIOBJ(hfont))
			}
			u := syscall.StringToUTF16(string(ch))
			var sz win.SIZE
			if win.GetTextExtentPoint32(hdc, &u[0], 1, &sz) {
				w = int(sz.CX)
			}
			if old != 0 {
				win.SelectObject(hdc, old)
			}
			win.ReleaseDC(hwnd, hdc)
		}
	}
	if w <= 0 {
		w = S(8)
	}

	d.mu.Lock()
	if d.wcache == nil {
		d.wcache = make(map[rune]int, 64)
	}
	d.wcache[ch] = w
	d.mu.Unlock()
	return w
}

func maxI(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// оставлено для совместимости со старым кодом темы
var _ = math.Abs
