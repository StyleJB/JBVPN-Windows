package main

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

// showSplit — окно настройки раздельного туннелирования по приложениям.
//
// Работает поверх текущих настроек: изменения применяются копией, в сессию
// попадают только по кнопке «Сохранить». Список — полные пути к .exe; движок
// сверяет и по полному пути, и по имени файла, поэтому переустановка
// приложения в другую папку правило не ломает.
func (a *App) showSplit() {
	if a.mw == nil {
		return
	}
	cfg := a.split
	cfg.Normalize()
	exes := append([]string{}, cfg.Exes...)

	var (
		dlg     *walk.Dialog
		enabled *walk.CheckBox
		exclRB  *walk.RadioButton
		inclRB  *walk.RadioButton
		list    *walk.ListBox
		blockV6 *walk.CheckBox
		ksCB    *walk.CheckBox
		hint    *walk.Label
	)

	// setList перерисовывает список: ListBox принимает []string напрямую,
	// поэтому после каждого изменения модели передаём копию среза.
	setList := func() {
		if list == nil {
			return
		}
		if err := list.SetModel(append([]string{}, exes...)); err != nil {
			log.Printf("список приложений не обновлён: %v", err)
		}
	}
	// setHint объясняет, что произойдёт с трафиком при текущем выборе: без
	// этого «исключить/включить» путают местами.
	setHint := func() {
		if hint == nil {
			return
		}
		switch {
		case !enabled.Checked():
			hint.SetText("Выключено: весь трафик идёт через VPN.")
		case len(exes) == 0:
			hint.SetText("Список пуст — весь трафик идёт через VPN.")
		case inclRB.Checked():
			hint.SetText(fmt.Sprintf("В VPN только %d выбранных приложений, остальные — напрямую.",
				len(exes)))
		default:
			hint.SetText(fmt.Sprintf("%d выбранных приложений идут напрямую, остальные — в VPN.",
				len(exes)))
		}
	}

	addExes := func(paths []string) {
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" || !strings.EqualFold(filepath.Ext(p), ".exe") {
				continue
			}
			cfg.Exes = append(cfg.Exes, p)
		}
		cfg.Normalize()
		exes = append([]string{}, cfg.Exes...)
		setList()
		setHint()
	}

	build := Dialog{
		AssignTo: &dlg,
		Title:    "JB VPN — раздельный туннель",
		Size:     Size{Width: 580, Height: 560},
		MinSize:  Size{Width: 520, Height: 500},
		Layout:   VBox{},
		Children: []Widget{
			CheckBox{
				AssignTo: &enabled,
				Text:     "Включить разделение по приложениям",
				Checked:  cfg.Enabled,
				OnCheckedChanged: func() {
					setHint()
				},
			},
			Label{Text: "Правило действует на весь трафик, который идёт через VPN-адаптер."},
			RadioButtonGroup{
				Buttons: []RadioButton{
					{
						AssignTo: &exclRB,
						Text:     "Выбранные приложения — мимо VPN, остальные — в VPN",
						OnClicked: func() {
							setHint()
						},
					},
					{
						AssignTo: &inclRB,
						Text:     "В VPN — только выбранные приложения, остальные — напрямую",
						OnClicked: func() {
							setHint()
						},
					},
				},
			},
			ListBox{AssignTo: &list, MinSize: Size{Height: 160}},
			Composite{
				Layout: HBox{},
				Children: []Widget{
					PushButton{
						Text: "Выбрать из установленных…",
						OnClicked: func() {
							// Список программ собирается один раз и живёт в
							// приложении: открытие окна не тормозит.
							a.showAppPicker(dlg, func(paths []string) {
								addExes(paths)
							})
						},
					},
					PushButton{
						Text: "Добавить .exe…",
						OnClicked: func() {
							fd := walk.FileDialog{
								Title:  "Выберите программу",
								Filter: "Программы (*.exe)|*.exe|Все файлы (*.*)|*.*",
							}
							ok, err := fd.ShowOpen(dlg)
							if err != nil {
								log.Printf("выбор файла: %v", err)
								return
							}
							if !ok || fd.FilePath == "" {
								return
							}
							addExes([]string{fd.FilePath})
						},
					},
					PushButton{
						Text: "Удалить",
						OnClicked: func() {
							i := list.CurrentIndex()
							if i < 0 || i >= len(exes) {
								return
							}
							exes = append(exes[:i], exes[i+1:]...)
							cfg.Exes = append([]string{}, exes...)
							setList()
							setHint()
						},
					},
					HSpacer{},
				},
			},
			Label{Text: "Имя файла без пути тоже работает: chrome.exe поймает браузер из любой папки."},
			CheckBox{
				AssignTo: &blockV6,
				Text:     "Блокировать IPv6 (рекомендуется: иначе часть соединений уходит мимо туннеля)",
				Checked:  cfg.BlockIPv6,
			},
			CheckBox{
				AssignTo: &ksCB,
				Text:     "Kill switch: при обрыве туннеля блокировать трафик, а не выпускать напрямую",
				Checked:  cfg.KillSwitch,
			},
			Label{AssignTo: &hint, Text: ""},
			VSpacer{},
			Composite{
				Layout: HBox{},
				Children: []Widget{
					HSpacer{},
					PushButton{
						Text: "Сохранить",
						OnClicked: func() {
							cfg.Enabled = enabled.Checked()
							cfg.BlockIPv6 = blockV6.Checked()
							cfg.KillSwitch = ksCB.Checked()
							if inclRB.Checked() {
								cfg.Mode = "include"
							} else {
								cfg.Mode = "exclude"
							}
							cfg.Exes = append([]string{}, exes...)
							cfg.Normalize()
							a.split = cfg
							a.saveSplit()
							if a.connected {
								a.logf("Настройки разделения изменены — переподключитесь, чтобы применить")
								walk.MsgBox(dlg, "JB VPN",
									"Настройки сохранены.\nПереподключитесь, чтобы правила применились.",
									walk.MsgBoxIconInformation)
							}
							dlg.Accept()
						},
					},
					PushButton{
						Text:      "Отмена",
						OnClicked: func() { dlg.Cancel() },
					},
				},
			},
		},
	}
	if err := build.Create(a.mw); err != nil {
		log.Printf("окно разделения не создано: %v", err)
		return
	}
	// RadioButton в декларативном API не имеет поля Checked: начальный выбор
	// ставим уже после создания окна, иначе группа остаётся с первым вариантом.
	if cfg.Mode == "include" {
		inclRB.SetChecked(true)
	} else {
		exclRB.SetChecked(true)
	}
	setList()
	setHint()
	dlg.Run()
}
