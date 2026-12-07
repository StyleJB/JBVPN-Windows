package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// powershell выполняет сценарий PowerShell без окна и возвращает его вывод.
// Используется только для чтения диагностических данных системы.
func powershell(script string, wait time.Duration) string {
	// Кодировку задаём явно: иначе русский текст из PowerShell приходит
	// в OEM-кодировке консоли и выглядит как «кракозябры».
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; "+script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var sb strings.Builder
	cmd.Stdout = &sb
	cmd.Stderr = &sb
	if err := cmd.Start(); err != nil {
		return ""
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
		_ = cmd.Process.Kill()
		<-done
	}
	return strings.TrimSpace(sb.String())
}

// appEvents печатает события журнала Windows про JBVPN.exe: именно там
// Windows записывает сбойный модуль («Имя сбойного модуля: ...»), даже когда
// сама программа не успела ничего записать в свой журнал.
func appEvents(w io.Writer) {
	fmt.Fprintln(w, "\n=== СОБЫТИЯ WINDOWS ПРО JBVPN.exe (последние 3 часа) ===")
	out := powershell(`$t=(Get-Date).AddHours(-3)
$ev = Get-WinEvent -FilterHashtable @{LogName='Application';StartTime=$t} -ErrorAction SilentlyContinue |
  Where-Object { $_.Message -match 'JBVPN' } | Select-Object -First 4
if (-not $ev) { 'Событий о сбоях JBVPN.exe нет.' }
foreach ($e in $ev) {
  $lines = ($e.Message -split "\r?\n") | Where-Object { $_ -match '\S' } | Select-Object -First 5
  '[' + $e.TimeCreated.ToString('dd.MM HH:mm:ss') + '] ' + $e.ProviderName + ' (id ' + $e.Id + ')'
  foreach ($l in $lines) { '    ' + $l.Trim() }
}`, 40*time.Second)
	if out == "" {
		out = "Не удалось прочитать журнал событий (нет прав или отключён)."
	}
	fmt.Fprintln(w, out)
}

// antivirus печатает список антивирусов, зарегистрированных в Windows.
// При коде выхода 0xFFFFFFFF это главный подозреваемый.
func antivirus(w io.Writer) {
	fmt.Fprintln(w, "\n=== АНТИВИРУСЫ В СИСТЕМЕ ===")
	out := powershell(`$av = Get-CimInstance -Namespace root/SecurityCenter2 -ClassName AntiVirusProduct -ErrorAction SilentlyContinue
if (-not $av) { 'Сторонние антивирусы не зарегистрированы (только Защитник Windows или ничего).'; exit }
foreach ($a in $av) { $a.displayName + '  state=0x' + ('{0:X}' -f $a.productState) }`, 30*time.Second)
	if out == "" {
		out = "Список получить не удалось."
	}
	fmt.Fprintln(w, out)
}

// writeTextFile пишет текст в UTF-8 с BOM: без BOM «Блокнот» на русской
// Windows открывает файл как ANSI, и отчёт превращается в кракозябры
// (именно так пришёл отчёт 1.6.1: «РїСЂРѕРІРµСЂРєР°»).
func writeTextFile(path, text string) error {
	buf := make([]byte, 0, len(text)+3)
	buf = append(buf, 0xEF, 0xBB, 0xBF)
	buf = append(buf, text...)
	return os.WriteFile(path, buf, 0o600)
}

// saveReport сохраняет весь вывод рядом с программой и копирует его в буфер
// обмена: пользователю остаётся нажать Ctrl+V в чате, ничего не выделяя.
func saveReport(dir string, text string) {
	name := filepath.Join(dir, "ИТОГ-ЗАПУСКА.txt")
	if err := writeTextFile(name, text); err != nil {
		fmt.Printf("Не удалось сохранить %s: %v\n", name, err)
	} else {
		fmt.Printf("\n>>> Отчёт сохранён: %s\n", name)
	}
	tmp := filepath.Join(os.TempDir(), "jbvpn-watch.txt")
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return
	}
	if err := copyClipboard(tmp); err == nil {
		fmt.Println(">>> ВЕСЬ ТЕКСТ УЖЕ В БУФЕР ОБМЕНА — в чате нажмите Ctrl+V и отправьте.")
	}
}

// copyClipboard кладёт содержимое файла в буфер обмена Windows.
func copyClipboard(path string) error {
	script := `$t = Get-Content -Raw -Encoding UTF8 '` + strings.ReplaceAll(path, "'", "''") + `'
Set-Clipboard -Value $t`
	// Кодировку задаём явно: иначе русский текст из PowerShell приходит
	// в OEM-кодировке консоли и выглядит как «кракозябры».
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; "+script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run()
}
