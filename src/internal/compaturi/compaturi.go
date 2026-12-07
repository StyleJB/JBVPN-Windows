// Package compaturi рисует окно «Проверка совместимости».
//
// Одно и то же содержимое показывает и отдельный лаунчер JBVPN-Check.exe
// (ShowStandalone — своё окно), и сама программа по кнопке (Show — модальное
// окно поверх главного). Так тексты и логика не расходятся.
package compaturi

import (
	"fmt"
	"os"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"jbvpn/win/internal/precheck"
)

// Options — что показать и что делать по кнопкам.
type Options struct {
	Owner      walk.Form
	AppVersion string
	// Run выполняет проверки заново (кнопка «Проверить снова» и первый показ).
	Run func() *precheck.Report
	// OnRun — кнопка «Запустить JB VPN»; nil — кнопки нет.
	OnRun     func()
	RunText   string
	OnOpenLog func()
}

// Show открывает проверку модальным окном поверх окна программы.
func Show(o Options) {
	dlg, err := walk.NewDialog(o.Owner)
	if err != nil {
		return
	}
	defer dlg.Dispose()

	dlg.SetTitle(fmt.Sprintf("Проверка совместимости — JB VPN %s", o.AppVersion))
	dlg.SetSize(walk.Size{Width: 720, Height: 580})
	_ = dlg.SetMinMaxSize(walk.Size{Width: 580, Height: 440}, walk.Size{})

	build(dlg, o, func() { dlg.Cancel() })
	dlg.Run()
}

// ShowStandalone открывает проверку отдельным окном и держит цикл сообщений —
// используется лаунчером, когда основная программа ещё не запущена.
func ShowStandalone(o Options) {
	mw, err := walk.NewMainWindow()
	if err != nil {
		return
	}
	defer mw.Dispose()

	mw.SetTitle(fmt.Sprintf("JB VPN %s — проверка совместимости", o.AppVersion))
	mw.SetSize(walk.Size{Width: 720, Height: 600})
	_ = mw.SetMinMaxSize(walk.Size{Width: 580, Height: 460}, walk.Size{})

	build(mw, o, func() { mw.Close() })

	mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if walk.App() != nil {
			walk.App().Exit(0)
		}
	})
	mw.Run()
}

// build создаёт всё содержимое в переданном контейнере (окно или диалог).
func build(parent walk.Container, o Options, onClose func()) {
	lay := walk.NewVBoxLayout()
	lay.SetMargins(walk.Margins{HNear: 14, VNear: 12, HFar: 14, VFar: 12})
	lay.SetSpacing(8)
	_ = parent.SetLayout(lay)

	verdict, err := walk.NewLabel(parent)
	if err != nil {
		return
	}
	if f, ferr := walk.NewFont("Segoe UI", 12, walk.FontBold); ferr == nil {
		verdict.SetFont(f)
	}

	sysLine, _ := walk.NewLabel(parent)
	hint, _ := walk.NewLabel(parent)
	hint.SetText("Проверка ничего не меняет в системе. Отчёт можно сохранить и отправить в поддержку.")
	hint.SetTextColor(walk.RGB(120, 124, 138))

	const teStyle = win.ES_MULTILINE | win.ES_AUTOVSCROLL | win.WS_VSCROLL | win.WS_TABSTOP
	box, err := walk.NewTextEditWithStyle(parent, teStyle)
	if err != nil {
		return
	}
	_ = box.SetReadOnly(true)
	if f, ferr := walk.NewFont("Consolas", 9, 0); ferr == nil {
		box.SetFont(f)
	}

	row, _ := walk.NewComposite(parent)
	rowLay := walk.NewHBoxLayout()
	rowLay.SetSpacing(8)
	_ = row.SetLayout(rowLay)

	addBtn := func(text string, width int, fn func()) *walk.PushButton {
		b, berr := walk.NewPushButton(row)
		if berr != nil {
			return nil
		}
		b.SetText(text)
		b.SetMinMaxSize(walk.Size{Width: width, Height: 30}, walk.Size{Width: width, Height: 30})
		if fn != nil {
			b.Clicked().Attach(fn)
		}
		return b
	}

	rep := o.Run()
	paint := func(r *precheck.Report) {
		verdict.SetText(r.Verdict())
		switch {
		case r.HasFail():
			verdict.SetTextColor(walk.RGB(190, 40, 55))
		case r.Warnings() > 0:
			verdict.SetTextColor(walk.RGB(190, 120, 20))
		default:
			verdict.SetTextColor(walk.RGB(30, 130, 70))
		}
		sysLine.SetText(r.SystemLine())
		box.SetText(r.Text())
	}
	paint(rep)

	addBtn("Проверить снова", 140, func() {
		rep = o.Run()
		paint(rep)
	})
	addBtn("Сохранить отчёт…", 145, func() {
		fd := walk.FileDialog{
			Title:    "Сохранить отчёт проверки",
			Filter:   "Текстовый файл (*.txt)|*.txt|Все файлы (*.*)|*.*",
			FilePath: "JB-VPN-проверка.txt",
		}
		if ok, ferr := fd.ShowSave(nil); ferr != nil || !ok {
			return
		}
		if werr := writeTextBOM(fd.FilePath, rep.Text()); werr != nil {
			walk.MsgBox(nil, "Не удалось сохранить", werr.Error(), walk.MsgBoxIconError)
		}
	})
	addBtn("Копировать", 105, func() {
		_ = walk.Clipboard().SetText(rep.Text())
	})
	if o.OnOpenLog != nil {
		addBtn("Открыть журнал", 130, o.OnOpenLog)
	}
	if o.OnRun != nil {
		label := o.RunText
		if label == "" {
			label = "Запустить JB VPN"
		}
		onRun := o.OnRun
		addBtn(label, 165, func() {
			onClose()
			onRun()
		})
	}
	walk.NewHSpacer(row)
	addBtn("Закрыть", 100, onClose)
}

// writeTextBOM пишет текст в UTF-8 с BOM — иначе «Блокнот» открывает отчёт
// с русским текстом как ANSI и показывает кракозябры.
func writeTextBOM(path, text string) error {
	buf := make([]byte, 0, len(text)+3)
	buf = append(buf, 0xEF, 0xBB, 0xBF)
	buf = append(buf, text...)
	return os.WriteFile(path, buf, 0o600)
}
