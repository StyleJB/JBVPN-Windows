package powerart

import (
	"image"
	"math"
)

// Shield — официальная кнопка-щит JB VPN: тёмная скруглённая плитка из Plate
// и эмблема щита из Emblem. Используется в NightHero; при выключенном
// состоянии плитка остаётся спокойной, при включённом — неон и пульсация.
func Shield(srcPNG []byte, side int, on, hot, down bool, pulse, scale float64) *image.RGBA {
	if side < 16 {
		return nil
	}
	if scale <= 0 {
		scale = 1
	}
	plate := Plate(Opts{
		W: side, H: side,
		On: on, Hover: hot, Pressed: down,
		Pulse: pulse,
		Scale: scale,
	})
	if plate == nil {
		return nil
	}
	emblemH := int(math.Round(float64(side) * 0.78))
	emblem := Emblem(srcPNG, emblemH, on, pulse)
	if emblem == nil {
		return plate
	}
	b := emblem.Bounds()
	x0 := (side - b.Dx()) / 2
	y0 := (side - b.Dy()) / 2
	// Emblem отдаёт RGBA с обычной (не premultiplied) альфой. Поэтому
	// смешиваем вручную: draw.Over на цветной плитке иначе даёт цветные
	// артефакты на полупрозрачных пикселях.
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			si := emblem.PixOffset(b.Min.X+x, b.Min.Y+y)
			a := int(emblem.Pix[si+3])
			if a == 0 {
				continue
			}
			di := plate.PixOffset(x0+x, y0+y)
			inv := 255 - a
			plate.Pix[di+0] = uint8((int(emblem.Pix[si+0])*a + int(plate.Pix[di+0])*inv + 127) / 255)
			plate.Pix[di+1] = uint8((int(emblem.Pix[si+1])*a + int(plate.Pix[di+1])*inv + 127) / 255)
			plate.Pix[di+2] = uint8((int(emblem.Pix[si+2])*a + int(plate.Pix[di+2])*inv + 127) / 255)
			plate.Pix[di+3] = 255
		}
	}
	return plate
}
