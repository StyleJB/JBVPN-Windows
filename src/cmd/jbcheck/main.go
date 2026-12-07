// JBVPN-Check.exe — лаунчер «Проверка и запуск».
//
// Отдельный небольшой файл, который можно дать даже тому, у кого основная
// программа не открывается: он определяет версию и разрядность Windows,
// проверяет файлы, ядро и блокировки — и показывает, что именно мешает,
// после чего сам запускает JB VPN.
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lxn/walk"
	"golang.org/x/sys/windows"

	"jbvpn/win/internal/compaturi"
	"jbvpn/win/internal/precheck"
)

// checkVersion — версия сборки проверки (совпадает с версией клиента).
var checkVersion = "1.11.15"

// forceCLI включается при сборке консольного варианта проверки
// (-X main.forceCLI=1): он печатает отчёт в чёрное окно и ждёт Enter —
// работает даже там, где графическое окно почему-то не открывается.
var forceCLI = "0"

// utf8Console переключает кодовую страницу консоли на UTF-8 — иначе русский
// текст консольного отчёта выглядит как «кракозябры» (cp866 вместо UTF-8).
func utf8Console() {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	if p := k32.NewProc("SetConsoleOutputCP"); p.Find() == nil {
		_, _, _ = p.Call(65001)
	}
	if p := k32.NewProc("SetConsoleCP"); p.Find() == nil {
		_, _, _ = p.Call(65001)
	}
}

func main() {
	dir := flag.String("dir", exeDir(), "папка с JBVPN.exe (по умолчанию — папка лаунчера)")
	cli := flag.Bool("cli", false, "только текст отчёта в консоль, без окна")
	watch := flag.Bool("watch", false, "запустить JBVPN.exe под наблюдением и показать код выхода")
	flag.Parse()

	run := func() *precheck.Report {
		r := precheck.Run(checkVersion, *dir)
		// Отчёт всегда оставляем на диске: даже если окно не откроется,
		// причина будет в check.txt.
		_ = writeTextFile(filepath.Join(*dir, "check.txt"), r.Text())
		return r
	}

	if *cli || forceCLI == "1" {
		utf8Console()
		var buf bytes.Buffer
		out := io.MultiWriter(os.Stdout, &buf)

		fmt.Fprint(out, run().Text())
		printLogs(*dir, out)
		if *watch || forceCLI == "1" {
			watchRun(*dir, out, 90*time.Second)
			fmt.Fprintln(out, "\n=== ЖУРНАЛ ПОСЛЕ ЭТОГО ЗАПУСКА (последние строки) ===")
			printLogs(*dir, out)
			appEvents(out)
			antivirus(out)
			saveReport(*dir, buf.String())
		}
		if forceCLI == "1" {
			fmt.Print("\nНажмите Enter, чтобы закрыть это окно...")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		}
		return
	}

	compaturi.ShowStandalone(compaturi.Options{
		AppVersion: checkVersion,
		Run:        run,
		RunText:    "Запустить JB VPN",
		OnRun:      func() { startApp(*dir) },
		OnOpenLog:  func() { openLog(*dir) },
	})
}

// startApp запускает основную программу и завершает лаунчер, чтобы не
// держать два окна.
func startApp(dir string) {
	exe := filepath.Join(dir, "JBVPN.exe")
	cmd := exec.Command(exe)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		walk.MsgBox(nil, "Не удалось запустить JB VPN",
			fmt.Sprintf("Файл: %s\nОшибка: %v\n\nПроверьте, что файл не удалён антивирусом\nи не заблокирован: «Свойства» → «Разблокировать».", exe, err),
			walk.MsgBoxIconError)
		return
	}
	os.Exit(0)
}

// openLog открывает папку с журналом программы.
func openLog(dir string) {
	paths := []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN"),
		dir,
		os.TempDir(),
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			showInExplorer(p)
			return
		}
	}
}

func showInExplorer(p string) {
	cmd := exec.Command("explorer", p)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func exeDir() string {
	p, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(p)
}
