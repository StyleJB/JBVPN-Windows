// Command shieldpreview renders the official Windows shield button for design review.
// Run from the src directory: go run ./cmd/shieldpreview
package main

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"

	"jbvpn/win/internal/powerart"
)

func main() {
	src, err := os.ReadFile("app_shield.png")
	if err != nil {
		log.Fatal(err)
	}
	const side = 320
	off := powerart.Shield(src, side, false, false, false, 0, 1)
	on := powerart.Shield(src, side, true, false, false, 0.25, 1)
	if off == nil || on == nil {
		log.Fatal("shield render failed")
	}

	canvas := image.NewRGBA(image.Rect(0, 0, 900, 460))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.RGBA{R: 7, G: 7, B: 15, A: 255}}, image.Point{}, draw.Src)
	draw.Draw(canvas, image.Rect(100, 70, 100+side, 70+side), off, image.Point{}, draw.Over)
	draw.Draw(canvas, image.Rect(480, 70, 480+side, 70+side), on, image.Point{}, draw.Over)

	f, err := os.Create("../docs/win-shield-prototype.png")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, canvas); err != nil {
		log.Fatal(err)
	}
	log.Print("wrote ../docs/win-shield-prototype.png")
}
