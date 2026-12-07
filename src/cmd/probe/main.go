package main

import (
	"log"
	"syscall"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

func main() {
	mw, err := walk.NewMainWindow()
	if err != nil {
		log.Fatal(err)
	}
	mw.SetTitle("probe")
	mw.SetSize(walk.Size{Width: 420, Height: 260})
	lay := walk.NewVBoxLayout()
	mw.SetLayout(lay)

	p, _ := walk.NewComposite(mw)
	bg, _ := walk.NewSolidColorBrush(walk.RGB(200, 20, 20))
	p.SetBackground(bg)
	p.SetLayout(walk.NewVBoxLayout())

	le, _ := walk.NewLineEdit(p)
	le.SetText("hello")
	le.SetTextColor(walk.RGB(255, 255, 0))
	sp := syscall.StringToUTF16Ptr(" ")
	win.SetWindowTheme(le.Handle(), sp, sp)
	le2, _ := walk.NewLineEdit(p)
	le2.SetText("plain")

	mw.Show()
	mw.Run()
}
