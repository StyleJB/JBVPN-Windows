package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Этот файл отвечает за «видимость» запуска: журнал в нескольких местах,
// консоль по флагу --console, предстартовые проверки файлов и отчёт --diag.
// Смысл простой: программа не должна закрываться молча — на диске всегда
// остаётся след с причиной, даже если её убил антивирус или политика.

// currentLogPath — путь журнала текущего запуска (для меню «Открыть журнал»).
var currentLogPath string

// openLogFile открывает журнал в первом доступном месте:
// %LOCALAPPDATA%\JBVPN, затем папка самой программы, затем TEMP.
// logMaxBytes — предел размера app.log. Дальше журнал прокручивается:
// app.log -> app.old.log (предыдущий удаляем). Без этого активный туннель
// раздувал файл до 90 МБ и открыть его было невозможно.
const logMaxBytes = 8 << 20

// rotWriter — писатель в журнал с ограничением размера.
type rotWriter struct {
	mu   sync.Mutex
	f    *os.File
	path string
	size int64
}

func (w *rotWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	if w.size > logMaxBytes {
		w.rotateLocked()
	}
	return n, err
}

func (w *rotWriter) rotateLocked() {
	_ = w.f.Close()
	w.f = nil
	_ = os.Remove(w.path + ".old")
	_ = os.Rename(w.path, w.path+".old")
	if f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		w.f = f
		w.size = 0
	}
}

func (w *rotWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

func openLogFile() (*os.File, string) {
	cands := []string{
		filepath.Join(appDir(), "app.log"),
		filepath.Join(exeDir(), "app.log"),
		filepath.Join(os.TempDir(), "jbvpn-app.log"),
	}
	var errs []string
	// Старый прокрученный журнал от прежних версий мог остаться огромным
	// (видели 86 МБ): активный журнал прокручивается сам, а .old никто не
	// чистил. Убираем его на старте, иначе место на диске не возвращается.
	for _, p := range cands {
		if st, err := os.Stat(p + ".old"); err == nil && st.Size() > logMaxBytes {
			_ = os.Remove(p + ".old")
		}
	}
	for _, p := range cands {
		if st, err := os.Stat(p); err == nil && st.Size() > logMaxBytes {
			_ = os.Remove(p + ".old")
			_ = os.Rename(p, p+".old")
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			currentLogPath = p
			return f, p
		}
		errs = append(errs, p+": "+err.Error())
	}
	log.Printf("журнал не открылся ни в одном месте: %s", strings.Join(errs, "; "))
	return nil, ""
}

// stderrSink держит файл с текстом паник открытым на всё время работы.
var stderrSink *os.File

// redirectStderr направляет стандартный поток ошибок в crash.log, если у
// процесса нет своей консоли. Go пишет туда текст паники вместе со стеком,
// причём из ЛЮБОЙ горутины — а без этого у оконной программы паника выглядит
// как «окно открылось и молча закрылось»: ни записи, ни ошибки.
// Паника в главной горутине ловится recover'ом, но паника в фоновой —
// нет, и без перенаправления её текст уходит в никуда.
func redirectStderr() {
	if stderrSink != nil {
		return
	}
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	con := k32.NewProc("GetConsoleWindow")
	if h, _, _ := con.Call(); h != 0 {
		return // есть консоль — текст ошибок и так виден
	}
	f, err := os.OpenFile(filepath.Join(appDir(), "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "\n===== %s: запуск, поток ошибок подключён к этому файлу =====\n",
		time.Now().Format("2006-01-02 15:04:05"))
	_ = f.Sync()
	set := k32.NewProc("SetStdHandle")
	const stdErrorHandle = 0xFFFFFFF4
	if r, _, _ := set.Call(uintptr(stdErrorHandle), f.Fd()); r == 0 {
		_ = f.Close()
		return
	}
	stderrSink = f
}

// attachConsole выделяет консоль (флаг --console), чтобы при двойном клике
// с ярлыка с параметром было видно паники и сообщения ядра.
func attachConsole() bool {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	alloc := k32.NewProc("AllocConsole")
	if r, _, _ := alloc.Call(); r == 0 {
		return false
	}
	h, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	os.Stdout = h
	os.Stderr = h
	return true
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.Size()
}

func fileSHA256(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return "нет доступа"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, 128<<20)); err != nil {
		return "ошибка чтения"
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// hasZoneIdentifier — файл скачан из интернета и Windows может его блокировать
// («Разблокировать» в свойствах). Частая причина «не запускается» на Win10/11.
func hasZoneIdentifier(path string) bool {
	_, err := os.Stat(path + ":Zone.Identifier")
	return err == nil
}

// preflight проверяет обязательные файлы рядом с программой и возвращает
// список проблем. Ничего не блокирует — только пишет в журнал и показывает
// одно понятное окно, если чего-то не хватает.
func preflight() []string {
	var problems []string
	coreName := "xray.exe"
	coreHint := "без ядра подключение невозможно"
	if legacyWindows() {
		// На Windows 7/8/8.1 современное ядро не запускается — проверяем то
		// ядро, которое реально будет использовано, и не требуем wintun.
		coreName = "xray7.exe"
		coreHint = "ядро для Windows 7/8/8.1 — без него подключение невозможно"
	}
	need := []struct {
		name string
		hint string
	}{
		{coreName, coreHint},
	}
	if !legacyWindows() {
		need = append(need, struct {
			name string
			hint string
		}{"wintun.dll", "нужен для режима VPN (TUN)"})
		// sing-box нужен только для раздельного туннеля. Без него программа
		// работает, поэтому это предупреждение, а не блокирующая ошибка:
		// раньше файл вообще не проверялся и его отсутствие выяснялось уже
		// в момент подключения («не найден sing-box.exe рядом с программой»).
		need = append(need, struct {
			name string
			hint string
		}{"sing-box.exe", "нужен для раздельного туннеля (остальное работает)"})
	}
	for _, n := range need {
		p := filepath.Join(exeDir(), n.name)
		if fileSize(p) < 0 {
			problems = append(problems, fmt.Sprintf("нет файла %s (%s)", n.name, n.hint))
			continue
		}
		if hasZoneIdentifier(p) {
			problems = append(problems, fmt.Sprintf("%s помечен как скачанный из интернета — снимите блокировку в свойствах файла", n.name))
		}
	}
	if hasZoneIdentifier(exePath()) {
		problems = append(problems, "сам JBVPN.exe помечен как скачанный из интернета — «Свойства» → «Разблокировать»")
	}
	for _, p := range problems {
		log.Printf("ПРЕДПРОВЕРКА: %s", p)
	}
	return problems
}

// antivirusList спрашивает Windows о зарегистрированных антивирусах:
// чаще всего именно они тихо удаляют xray.exe или блокируют запуск.
func antivirusList() string {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-CimInstance -Namespace root/SecurityCenter2 -ClassName AntiVirusProduct | ForEach-Object { $_.displayName }")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return "не удалось опросить (нормально для некоторых сборок Windows)"
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "не зарегистрирован"
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\r\n", " ")), ", ")
}

// diagReport собирает полный отчёт о среде: его присылают, когда «запускается
// и сразу закрывается», и причина видна без догадок.
func diagReport(logPath string) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\r\n", a...) }

	w("JB VPN %s — диагностика", appVersion)
	w("время: %s", time.Now().Format("2006-01-02 15:04:05"))
	w("ОС: Windows %s, arch=%s, elevated=%v", osVersion(), runtime.GOARCH, isElevated())
	w("exe: %s", exePath())
	w("папка: %s", exeDir())
	w("данные: %s", appDir())
	w("журнал: %s", logPath)
	w("параметры командной строки: %v", os.Args[1:])
	w("")

	w("— файлы рядом с программой —")
	for _, n := range []string{"JBVPN.exe", "xray.exe", "sing-box.exe", "xray7.exe", "wintun.dll", "app.ico", "geoip.dat", "geosite.dat"} {
		p := filepath.Join(exeDir(), n)
		sz := fileSize(p)
		if sz < 0 {
			w("  %-12s ОТСУТСТВУЕТ", n)
			continue
		}
		w("  %-12s %10d байт  sha256:%s  заблокирован(Zone.Identifier): %v", n, sz, fileSHA256(p), hasZoneIdentifier(p))
	}
	w("")
	w("— сессия —")
	s := LoadSession()
	if s.Token == "" {
		w("  сохранённой сессии нет")
	} else {
		w("  сессия есть: %s", s.Email)
	}
	w("")
	w("— адаптер TUN —")
	if exists, enabled := tunAdapterState("JBVPN"); !exists {
		w("  адаптера JBVPN нет (создаётся при подключении)")
	} else if enabled {
		w("  адаптер JBVPN есть, включён")
	} else {
		w("  адаптер JBVPN есть, ОТКЛЮЧЁН — режим VPN (TUN) не поднимется, пока его не включить")
	}
	w("")
	w("— антивирусы (SecurityCenter2) —")
	w("  %s", antivirusList())
	w("")
	w("— последние 60 строк журнала —")
	if raw, err := os.ReadFile(logPath); err == nil {
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		if len(lines) > 60 {
			lines = lines[len(lines)-60:]
		}
		for _, l := range lines {
			w("  %s", l)
		}
	} else {
		w("  журнал недоступен: %v", err)
	}
	return b.String()
}

// writeTextBOM пишет текст в UTF-8 с BOM: без BOM «Блокнот» на русской
// Windows читает файл как ANSI, и отчёт выглядит кракозябрами.
func writeTextBOM(path, text string) error {
	buf := make([]byte, 0, len(text)+3)
	buf = append(buf, 0xEF, 0xBB, 0xBF)
	buf = append(buf, text...)
	return os.WriteFile(path, buf, 0o600)
}

// writeDiagFile собирает отчёт и сохраняет его рядом с журналом (или во TEMP).
func writeDiagFile() (string, error) {
	report := diagReport(currentLogPath)
	out := filepath.Join(appDir(), "diag.txt")
	err := writeTextBOM(out, report)
	if err != nil {
		out = filepath.Join(os.TempDir(), "jbvpn-diag.txt")
		err = writeTextBOM(out, report)
	}
	return out, err
}
