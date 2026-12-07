package main

import (
	"bytes"
	_ "embed"
	"image/png"
	"sync"

	"github.com/lxn/walk"
)

// Логотип бренда (тот же, что на jbvpn.ru): щит JB.
//
//go:embed jb_logo.png
var logoPNG []byte

var (
	logoOnce sync.Once
	logoBmp  *walk.Bitmap
)

// logoBitmap лениво декодирует логотип для шапки окна.
func logoBitmap() *walk.Bitmap {
	logoOnce.Do(func() {
		im, err := png.Decode(bytes.NewReader(logoPNG))
		if err != nil {
			return
		}
		logoBmp, _ = walk.NewBitmapFromImage(im)
	})
	return logoBmp
}
