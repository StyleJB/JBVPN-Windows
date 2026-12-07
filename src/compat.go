package main

import (
	"log"
	"path/filepath"

	"jbvpn/win/internal/compaturi"
	"jbvpn/win/internal/precheck"
)

// showCompat открывает окно проверки совместимости (кнопка на экране входа
// и пункт в меню трея). Отчёт заодно кладём в папку данных: если пользователь
// не сохранил его вручную, файл всё равно останется для поддержки.
func (a *App) showCompat() {
	dir := exeDir()
	compaturi.Show(compaturi.Options{
		Owner:      a.mw,
		AppVersion: appVersion,
		Run: func() *precheck.Report {
			r := precheck.Run(appVersion, dir)
			if err := writeTextBOM(filepath.Join(appDir(), "check.txt"), r.Text()); err != nil {
				log.Printf("check.txt не записан: %v", err)
			}
			return r
		},
		OnOpenLog: func() {
			if currentLogPath != "" {
				openInExplorer(currentLogPath)
				return
			}
			openInExplorer(appDir())
		},
	})
}

// autoCompatCheck — фоновая проверка сразу после старта: если есть
// блокирующие проблемы, показываем окно сами, не дожидаясь, пока
// пользователь найдёт кнопку. Без проблем окно не всплывает.
func (a *App) autoCompatCheck() {
	a.goSafe("compat", func() {
		r := precheck.Run(appVersion, exeDir())
		if !r.HasFail() {
			log.Printf("автопроверка: блокирующих проблем нет")
			return
		}
		log.Printf("автопроверка: найдено блокирующих проблем — показываю окно")
		a.ui(a.showCompat)
	})
}
