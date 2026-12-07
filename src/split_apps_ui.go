package main

import (
	"fmt"
	"log"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

// showAppPicker — окно выбора из программ, установленных на компьютере.
//
// Список собирается в фоне (обход меню «Пуск», реестра и папок программ может
// занять секунду-другую), окно при этом открывается сразу. Результат
// запоминается в приложении: следующее открытие показывает список мгновенно,
// а кнопка «Обновить список» пересобирает его заново.
func (a *App) showAppPicker(owner walk.Form, onAdd func(paths []string)) {
	if owner == nil {
		return
	}

	var (
		dlg     *walk.Dialog
		search  *walk.LineEdit
		list    *walk.ListBox
		status  *walk.Label
		busy    bool
		shown   []installedApp // что реально в списке (после фильтра)
		refresh func()
		scan    func()
	)

	refresh = func() {
		q := strings.ToLower(strings.TrimSpace(search.Text()))
		shown = shown[:0]
		for _, app := range a.apps {
			if q == "" || strings.Contains(strings.ToLower(app.Name), q) ||
				strings.Contains(strings.ToLower(app.Path), q) {
				shown = append(shown, app)
			}
		}
		model := make([]string, 0, len(shown))
		for _, app := range shown {
			model = append(model, fmt.Sprintf("%s   —   %s", app.Name, app.Path))
		}
		if err := list.SetModel(model); err != nil {
			log.Printf("список программ не обновлён: %v", err)
			return
		}
		if busy {
			status.SetText("Сканирую установленные программы…")
		} else if len(shown) == 0 && len(a.apps) == 0 {
			status.SetText("Программы не найдены — добавьте .exe вручную.")
		} else {
			status.SetText(fmt.Sprintf("Найдено: %d", len(shown)))
		}
	}

	scan = func() {
		if busy {
			return
		}
		busy = true
		refresh()
		go func() {
			apps := scanInstalledApps()
			logAppsShort(apps)
			dlg.Synchronize(func() {
				a.apps = apps
				busy = false
				refresh()
			})
		}()
	}

	addSelected := func(closeAfter bool) {
		idx := list.SelectedIndexes()
		if len(idx) == 0 {
			if cur := list.CurrentIndex(); cur >= 0 {
				idx = []int{cur}
			}
		}
		var paths []string
		for _, i := range idx {
			if i >= 0 && i < len(shown) {
				paths = append(paths, shown[i].Path)
			}
		}
		if len(paths) == 0 {
			return
		}
		onAdd(paths)
		if closeAfter {
			dlg.Accept()
		}
	}

	build := Dialog{
		AssignTo: &dlg,
		Title:    "JB VPN — установленные программы",
		Size:     Size{Width: 660, Height: 560},
		MinSize:  Size{Width: 520, Height: 420},
		Layout:   VBox{},
		Children: []Widget{
			Label{Text: "Отметьте программы (Ctrl или Shift — несколько), затем «Добавить»."},
			LineEdit{
				AssignTo:      &search,
				OnTextChanged: func() { refresh() },
			},
			ListBox{
				AssignTo:        &list,
				MinSize:         Size{Height: 320},
				OnItemActivated: func() { addSelected(true) },
			},
			Label{AssignTo: &status, Text: ""},
			Composite{
				Layout: HBox{},
				Children: []Widget{
					PushButton{
						Text:      "Добавить",
						OnClicked: func() { addSelected(false) },
					},
					PushButton{
						Text:      "Обновить список",
						OnClicked: func() { scan() },
					},
					HSpacer{},
					PushButton{
						Text:      "Закрыть",
						OnClicked: func() { dlg.Accept() },
					},
				},
			},
		},
	}
	if err := build.Create(owner); err != nil {
		log.Printf("окно выбора программ не создано: %v", err)
		return
	}
	if a.apps != nil {
		refresh()
	} else {
		scan()
	}
	dlg.Run()
}
