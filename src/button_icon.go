package main

import (
	"bytes"
	_ "embed"
	"image"
	"image/png"
	"math"
	"sync"

	"github.com/lxn/walk"
)

// Логотип бренда JB VPN (щит с «JB») для кнопки подключения.
//
//go:embed jb_logo256.png
var brandLogoPNG []byte

var (
	brandOnce   sync.Once
	brandSrc    image.Image
	logoBmpMu   sync.Mutex
	logoBmpBySz = map[int]*walk.Bitmap{}
	haloMu      sync.Mutex
	haloByKey   = map[uint32]*walk.Bitmap{}
)

func brandSource() image.Image {
	brandOnce.Do(func() {
		im, err := png.Decode(bytes.NewReader(brandLogoPNG))
		if err == nil {
			brandSrc = im
		}
	})
	return brandSrc
}

// resizeBilinear уменьшает картинку в заданную высоту (пропорционально).
func resizeBilinear(src image.Image, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if h < 8 || sw < 1 || sh < 1 {
		return nil
	}
	w := int(math.Round(float64(sw) * float64(h) / float64(sh)))
	if w < 1 {
		w = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	// Представление источника в RGBA с пиксельным доступом.
	srgba, ok := src.(*image.RGBA)
	if !ok {
		srgba = image.NewRGBA(image.Rect(0, 0, sw, sh))
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				srgba.Set(x, y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	}
	scaleX := float64(sh) / float64(h) // источник на единицу назначения
	scaleY := scaleX
	if sw != sh {
		scaleX = float64(sw) / float64(w)
	}
	for y := 0; y < h; y++ {
		sy := (float64(y)+0.5)*scaleY - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		for x := 0; x < w; x++ {
			sx := (float64(x)+0.5)*scaleX - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			i00 := srgba.PixOffset(clampI(x0, 0, sw-1), clampI(y0, 0, sh-1))
			i10 := srgba.PixOffset(clampI(x0+1, 0, sw-1), clampI(y0, 0, sh-1))
			i01 := srgba.PixOffset(clampI(x0, 0, sh-1), clampI(y0+1, 0, sh-1))
			i11 := srgba.PixOffset(clampI(x0+1, 0, sw-1), clampI(y0+1, 0, sh-1))
			di := dst.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				// Предумноженное альфа-смешивание по каждому каналу.
				v := bilinear4(
					float64(srgba.Pix[i00+c]), float64(srgba.Pix[i10+c]),
					float64(srgba.Pix[i01+c]), float64(srgba.Pix[i11+c]), fx, fy,
				)
				dst.Pix[di+c] = uint8(math.Max(0, math.Min(255, v+0.5)))
			}
		}
	}
	return dst
}

func bilinear4(a, b, c, d, fx, fy float64) float64 {
	top := a + (b-a)*fx
	bot := c + (d-c)*fx
	return top + (bot-top)*fy
}

func clampI(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// logoBitmapFor отдаёт логотип нужной высоты (с кэшем по размеру).
func logoBitmapFor(h int) *walk.Bitmap {
	if h < 8 {
		return nil
	}
	logoBmpMu.Lock()
	if bm, ok := logoBmpBySz[h]; ok {
		logoBmpMu.Unlock()
		return bm
	}
	logoBmpMu.Unlock()

	src := brandSource()
	if src == nil {
		return nil
	}
	im := resizeBilinear(src, h)
	if im == nil {
		return nil
	}
	bm, err := walk.NewBitmapFromImage(im)
	if err != nil {
		return nil
	}
	logoBmpMu.Lock()
	defer logoBmpMu.Unlock()
	if old, ok := logoBmpBySz[h]; ok {
		bm.Dispose()
		return old
	}
	logoBmpBySz[h] = bm
	return bm
}

// haloImage рисует мягкое радиальное свечение заданного цвета (RGBA).
func haloImage(c walk.Color) *walk.Bitmap {
	haloMu.Lock()
	if bm, ok := haloByKey[uint32(c)]; ok {
		haloMu.Unlock()
		return bm
	}
	haloMu.Unlock()

	const n = 128
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	r := float64(c&0xFF) / 255
	g := float64((c>>8)&0xFF) / 255
	b := float64((c>>16)&0xFF) / 255
	cx, cy := float64(n)/2, float64(n)/2
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx := (float64(x) + 0.5 - cx) / cx
			dy := (float64(y) + 0.5 - cy) / cy
			d := math.Hypot(dx, dy)
			if d >= 1 {
				continue
			}
			// Плавное затухание: яркое ядро + мягкий ореол.
			a := math.Pow(1-d, 2.2)
			core := math.Pow(1-d, 6)
			ai := uint8(math.Min(255, a*200+core*55))
			di := img.PixOffset(x, y)
			img.Pix[di+0] = uint8(math.Min(255, (r*0.75+core*0.5)*255))
			img.Pix[di+1] = uint8(math.Min(255, (g*0.75+core*0.55)*255))
			img.Pix[di+2] = uint8(math.Min(255, (b*0.75+core*0.6)*255))
			img.Pix[di+3] = ai
		}
	}
	bm, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return nil
	}
	haloMu.Lock()
	defer haloMu.Unlock()
	haloByKey[uint32(c)] = bm
	return bm
}
