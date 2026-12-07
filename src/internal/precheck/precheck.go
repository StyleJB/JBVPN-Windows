// Package precheck — проверка совместимости перед запуском JB VPN.
//
// Задача: до старта приложения сказать пользователю человеческим языком,
// что за система у него стоит (версия, разрядность), и что именно помешает
// запуску — а не молча закрыться. Проверки не меняют систему и не требуют
// прав администратора; единственное действие — короткий запуск ядра
// `xray*.exe version`, чтобы убедиться, что его не съел антивирус.
package precheck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Level — важность результата отдельной проверки.
type Level int

const (
	OK Level = iota
	Info
	Warn
	Fail
)

// Check — одна проверка.
type Check struct {
	Level  Level
	Title  string
	Detail string // что обнаружено
	Fix    string // что сделать
}

// Report — результат полного прогона.
type Report struct {
	AppVersion string
	ExeDir     string
	WinName    string
	Build      uint32
	Major      uint32
	Minor      uint32
	OS64       bool
	Exe64      bool
	Legacy     bool // система младше Windows 10 → только прокси
	Elevated   bool
	When       time.Time
	Checks     []Check
}

// HasFail — есть ли хоть одна блокирующая проблема.
func (r *Report) HasFail() bool {
	for _, c := range r.Checks {
		if c.Level == Fail {
			return true
		}
	}
	return false
}

// Warnings — сколько предупреждений (не блокируют запуск).
func (r *Report) Warnings() int {
	n := 0
	for _, c := range r.Checks {
		if c.Level == Warn {
			n++
		}
	}
	return n
}

// SystemLine — строка «какая система и какая программа» для шапки окна:
// именно её пользователь ищет, когда спрашивает «а у меня 64 или 86».
func (r *Report) SystemLine() string {
	osArch := "32-битная"
	if r.OS64 {
		osArch = "64-битная"
	}
	exeArch := "32-битная (x86)"
	if r.Exe64 {
		exeArch = "64-битная (x64)"
	}
	sp := ""
	if r.Major == 6 && r.Minor == 1 && r.Build >= 7601 {
		sp = ", Service Pack 1"
	}
	return fmt.Sprintf("Система: %s, %s%s (сборка %d)  ·  эта программа: %s",
		osArch, r.WinName, sp, r.Build, exeArch)
}

// Verdict — короткий итог для крупной надписи.
func (r *Report) Verdict() string {
	fails, warns := 0, r.Warnings()
	for _, c := range r.Checks {
		if c.Level == Fail {
			fails++
		}
	}
	switch {
	case fails > 0:
		return fmt.Sprintf("Запуск невозможен: проблем — %d", fails)
	case warns > 0:
		return fmt.Sprintf("Запустить можно, предупреждений — %d", warns)
	default:
		return "Всё в порядке — можно запускать"
	}
}

// Text — отчёт простым текстом: для окна, буфера обмена и файла check.txt.
func (r *Report) Text() string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\r\n", a...) }

	w("JB VPN %s — проверка совместимости", r.AppVersion)
	w("Время: %s", r.When.Format("2006-01-02 15:04:05"))
	w("%s", r.SystemLine())
	w("Папка программы: %s", r.ExeDir)
	if r.Elevated {
		w("Права: администратор")
	} else {
		w("Права: обычный пользователь (для прокси-режима достаточно)")
	}
	if r.Legacy {
		w("Режимы: только «Прокси» — TUN требует ядро на Go 1.22+, а оно не работает младше Windows 10")
	} else {
		w("Режимы: «VPN» (TUN) и «Прокси»")
	}
	w("")
	w("ИТОГ: %s", r.Verdict())
	w("")
	for _, c := range r.Checks {
		w("%s %s", marker(c.Level), c.Title)
		if c.Detail != "" {
			w("      %s", c.Detail)
		}
		if c.Fix != "" && c.Level != OK && c.Level != Info {
			w("      → %s", c.Fix)
		}
	}
	b.WriteString("\r\nЕсли проблему не удаётся решить — пришлите этот файл в поддержку.\r\n")
	return b.String()
}

func marker(l Level) string {
	switch l {
	case OK:
		return "[ OK ]"
	case Warn:
		return "[ !  ]"
	case Fail:
		return "[ !! ]"
	default:
		return "[ -- ]"
	}
}

// Run выполняет все проверки для программы, лежащей в dir.
func Run(appVersion, dir string) *Report {
	r := &Report{AppVersion: appVersion, ExeDir: dir, When: time.Now()}

	v := windows.RtlGetVersion()
	if v != nil {
		r.Major, r.Minor, r.Build = v.MajorVersion, v.MinorVersion, v.BuildNumber
	}
	r.WinName = winName(r.Major, r.Minor, r.Build)
	r.OS64 = osIs64()
	r.Exe64 = runtime.GOARCH == "amd64"
	r.Legacy = v != nil && v.MajorVersion > 0 && v.MajorVersion < 10
	r.Elevated = isElevated()

	// 1. Версия Windows.
	switch {
	case v == nil:
		r.Checks = append(r.Checks, Check{Level: Warn, Title: "Версия Windows",
			Detail: "не удалось определить версию системы"})
	case r.Major < 6 || (r.Major == 6 && r.Minor == 0):
		r.Checks = append(r.Checks, Check{Level: Fail, Title: "Версия Windows",
			Detail: fmt.Sprintf("%s (сборка %d) — не поддерживается", r.WinName, r.Build),
			Fix:    "нужна Windows 7 SP1 или новее; на XP/2003 программа не запускается"})
	default:
		r.Checks = append(r.Checks, Check{Level: OK, Title: "Версия Windows",
			Detail: fmt.Sprintf("%s, сборка %d — поддерживается", r.WinName, r.Build)})
	}

	// 2. Service Pack 1 на «семёрке»: без него Go-программа не стартует.
	if r.Major == 6 && r.Minor == 1 {
		if r.Build >= 7601 {
			r.Checks = append(r.Checks, Check{Level: OK, Title: "Пакет обновлений SP1",
				Detail: "Service Pack 1 установлен (сборка 7601)"})
		} else {
			r.Checks = append(r.Checks, Check{Level: Fail, Title: "Пакет обновлений SP1",
				Detail: "Windows 7 без Service Pack 1 (сборка " + fmt.Sprint(r.Build) + ") — программа не запустится",
				Fix:    "установите Service Pack 1 (KB976932) через центр обновления Windows"})
		}
	}

	// 3. Разрядность: главный источник «запускается и сразу закрывается»,
	//    когда на 32-битную систему кладут 64-битный файл.
	switch {
	case !r.OS64 && r.Exe64:
		r.Checks = append(r.Checks, Check{Level: Fail, Title: "Разрядность системы и программы",
			Detail: "система 32-битная, а запущен 64-битный файл — Windows его не откроет",
			Fix:    "запустите 32-битную версию: JB-VPN-…-x86.exe (архив -win32)"})
	case r.OS64 && !r.Exe64:
		r.Checks = append(r.Checks, Check{Level: Warn, Title: "Разрядность системы и программы",
			Detail: "система 64-битная, запущена 32-битная программа — работать будет, но медленнее",
			Fix:    "лучше взять 64-битную версию (архив -win64)"})
	default:
		arch := "32-битные (x86)"
		if r.Exe64 {
			arch = "64-битные (x64)"
		}
		r.Checks = append(r.Checks, Check{Level: OK, Title: "Разрядность системы и программы",
			Detail: "система и программа " + arch + " — совпадают"})
	}

	// 4. Обязательные файлы.
	r.Checks = append(r.Checks, checkFiles(dir, r.Legacy)...)

	// 5. Ядро действительно запускается (ловит антивирус и «не та» система).
	r.Checks = append(r.Checks, checkCore(dir, r.Legacy)...)

	// 6. Блокировка скачанных файлов (метка «из интернета»).
	r.Checks = append(r.Checks, checkBlocked(dir)...)

	// 7. Уже запущенный экземпляр — из-за него второй запуск сразу выходит.
	// Запущенная копия из ЭТОЙ папки — норма (программа живёт в трее), и
	// пугать этим пользователя нельзя: раньше проверка ставила «Внимание»
	// даже когда всё в порядке, и человек думал, что что-то сломано.
	if already, known := runningInstance(); known && already {
		copies, enumErr := enumerateCopies()
		switch {
		case enumErr != nil:
			// Список процессов не получен: мьютекс кем-то занят, но кто это —
			// неизвестно. Пугать «мёртвым экземпляром» нельзя, совета
			// «закройте процесс» — тоже: врёт и то, и другое.
			r.Checks = append(r.Checks, Check{Level: OK, Title: "Уже запущенный JB VPN",
				Detail: "пометка запуска занята — похоже, программа уже работает (значок рядом с часами)"})
		case otherDirCopy(copies, dir) != "":
			r.Checks = append(r.Checks, Check{Level: Warn, Title: "Уже запущенный JB VPN",
				Detail: "работает копия из другой папки: " + otherDirCopy(copies, dir),
				Fix:    "закройте именно её («Диспетчер задач» → JBVPN.exe → «Снять задачу») и запускайте программу из этой папки"})
		case len(copies) > 0:
			r.Checks = append(r.Checks, Check{Level: OK, Title: "Уже запущенный JB VPN",
				Detail: fmt.Sprintf("программа работает из этой папки (PID %d) — значок JB VPN рядом с часами", copies[0].pid)})
		default:
			// Мьютекс есть, а процессов JBVPN нет во всей системе: пометка
			// осталась от прошлого запуска. Новая версия программы снимает её
			// сама и запускается, поэтому это не проблема, а справка.
			r.Checks = append(r.Checks, Check{Level: Info, Title: "Уже запущенный JB VPN",
				Detail: "след от прошлого запуска — программа снимет его сама и запустится"})
		}
	} else {
		r.Checks = append(r.Checks, Check{Level: OK, Title: "Уже запущенный JB VPN",
			Detail: "других копий не найдено"})
	}

	// 8. Куда писать журнал: без этого не будет даже причины сбоя.
	r.Checks = append(r.Checks, checkDataDir()...)

	// 9. Свободное место.
	r.Checks = append(r.Checks, checkDisk(dir)...)

	return r
}

// ---------------------------------------------------------------------------
// отдельные проверки

func checkFiles(dir string, legacy bool) []Check {
	type need struct {
		name string
		why  string
		must bool
	}
	list := []need{{"JBVPN.exe", "сама программа", true}}
	if legacy {
		list = append(list, need{"xray7.exe", "ядро для Windows 7/8/8.1 (прокси)", true})
	} else {
		list = append(list,
			need{"xray.exe", "ядро Xray", true},
			need{"wintun.dll", "драйвер TUN для режима VPN", true})
	}
	list = append(list,
		need{"geoip.dat", "база гео-правил", false},
		need{"geosite.dat", "база гео-правил", false})

	var missing []string
	for _, n := range list {
		p := filepath.Join(dir, n.name)
		if size(p) < 0 {
			if n.must {
				missing = append(missing, n.name+" ("+n.why+")")
			}
			continue
		}
	}
	if len(missing) > 0 {
		return []Check{{Level: Fail, Title: "Файлы программы",
			Detail: "не хватает: " + strings.Join(missing, ", "),
			Fix:    "распакуйте архив целиком в одну папку (все файлы должны лежать рядом с JBVPN.exe)"}}
	}
	var optional []string
	for _, n := range list {
		if !n.must && size(filepath.Join(dir, n.name)) < 0 {
			optional = append(optional, n.name)
		}
	}
	c := Check{Level: OK, Title: "Файлы программы", Detail: "все обязательные файлы на месте"}
	if len(optional) > 0 {
		c.Level = Warn
		c.Detail = "нет " + strings.Join(optional, ", ") + " — подключение будет работать, но правила маршрутизации по сайтам могут не применяться"
	}
	return []Check{c}
}

func checkCore(dir string, legacy bool) []Check {
	name := "xray.exe"
	if legacy {
		name = "xray7.exe"
	}
	p := filepath.Join(dir, name)
	if size(p) < 0 {
		return nil // об отсутствии уже сказано в «Файлы программы»
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p, "version")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscallHidden
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil && text == "" {
		detail := "ядро " + name + " не запускается: " + err.Error()
		if ctx.Err() != nil {
			detail = "ядро " + name + " не ответило за 8 секунд"
		}
		return []Check{{Level: Fail, Title: "Запуск ядра", Detail: detail,
			Fix: "скорее всего файл удалён или заблокирован антивирусом — проверьте карантин и «Свойства → Разблокировать»"}}
	}
	first := text
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = strings.TrimSpace(first[:i])
	}
	if first == "" {
		first = "ядро ответило без версии"
	}
	if len(first) > 120 {
		first = first[:120] + "…"
	}
	return []Check{{Level: OK, Title: "Запуск ядра", Detail: name + ": " + first}}
}

func checkBlocked(dir string) []Check {
	var blocked []string
	for _, n := range []string{"JBVPN.exe", "xray.exe", "xray7.exe", "JBVPN-Check.exe"} {
		if hasZoneID(filepath.Join(dir, n)) {
			blocked = append(blocked, n)
		}
	}
	if len(blocked) == 0 {
		return []Check{{Level: OK, Title: "Блокировка скачанных файлов",
			Detail: "метки «скачано из интернета» нет"}}
	}
	return []Check{{Level: Warn, Title: "Блокировка скачанных файлов",
		Detail: "помечены как скачанные: " + strings.Join(blocked, ", "),
		Fix:    "правой кнопкой по файлу → «Свойства» → внизу «Разблокировать» → «ОК»"}}
}

func checkDataDir() []Check {
	dir := dataDir()
	if dir == "" {
		return []Check{{Level: Warn, Title: "Папка для журнала",
			Detail: "не удалось определить %LOCALAPPDATA%",
			Fix:    "программа будет писать журнал рядом с собой"}}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return []Check{{Level: Warn, Title: "Папка для журнала",
			Detail: "не удалось создать " + dir + ": " + err.Error(),
			Fix:    "журнал будет писаться в папку программы или в TEMP"}}
	}
	probe := filepath.Join(dir, ".write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
		return []Check{{Level: Fail, Title: "Папка для журнала",
			Detail: "нет прав на запись в " + dir,
			Fix:    "проверьте права на папку или запустите программу от администратора"}}
	}
	_ = os.Remove(probe)
	return []Check{{Level: OK, Title: "Папка для журнала", Detail: dir + " — доступна на запись"}}
}

func checkDisk(dir string) []Check {
	free, ok := freeBytes(dir)
	if !ok {
		return nil
	}
	mb := free / (1024 * 1024)
	if mb < 100 {
		return []Check{{Level: Warn, Title: "Свободное место на диске",
			Detail: fmt.Sprintf("%d МБ — очень мало", mb),
			Fix:    "освободите место: программе и ядру нужно писать файлы"}}
	}
	return []Check{{Level: OK, Title: "Свободное место на диске",
		Detail: fmt.Sprintf("%d МБ свободно", mb)}}
}

// ---------------------------------------------------------------------------
// системные мелочи

func winName(major, minor, build uint32) string {
	switch {
	case major == 6 && minor == 1:
		return "Windows 7"
	case major == 6 && minor == 2:
		return "Windows 8"
	case major == 6 && minor == 3:
		return "Windows 8.1"
	case major == 10 && build >= 22000:
		return "Windows 11"
	case major == 10:
		return "Windows 10"
	case major == 5:
		return "Windows XP / 2003"
	case major == 0:
		return "неизвестная система"
	}
	return fmt.Sprintf("Windows %d.%d", major, minor)
}

// osIs64 определяет разрядность именно системы (не процесса):
// 64-битный процесс уже означает 64-битную систему, а 32-битный процесс на
// 64-битной системе получает PROCESSOR_ARCHITEW6432.
func osIs64() bool {
	if runtime.GOARCH == "amd64" {
		return true
	}
	return os.Getenv("PROCESSOR_ARCHITEW6432") != "" || os.Getenv("PROCESSOR_ARCHITECTURE") == "AMD64"
}

func isElevated() bool {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return false
	}
	defer tok.Close()
	return tok.IsElevated()
}

var syscallHidden = syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}

func size(p string) int64 {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return -1
	}
	return st.Size()
}

func hasZoneID(p string) bool {
	_, err := os.Stat(p + ":Zone.Identifier")
	return err == nil
}

func dataDir() string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "JBVPN")
	}
	return ""
}

// procCopy — запущенная копия JBVPN.exe.
type procCopy struct {
	pid  int
	path string
}

// runningCopies перечисляет запущенные JBVPN.exe с их папками: если программа
// уже работает из другого места (portable-сборка рядом с установленной),
// второй запуск молча выходит — и это выглядит как «открылось и закрылось».
// runningCopies — запущенные копии JBVPN.exe. Перечисление идёт через Win32
// (см. enumerateCopies): PowerShell в этом месте давал молчаливый пустой
// список, и проверка принимала живую программу за «мёртвую» пометку запуска.
func runningCopies() []procCopy {
	copies, err := enumerateCopies()
	if err != nil {
		return nil
	}
	return copies
}

// otherDirCopy возвращает папку запущенной копии, если она отличается от нашей.
func otherDirCopy(copies []procCopy, dir string) string {
	clean := func(p string) string {
		return strings.ToLower(strings.TrimRight(filepath.Clean(p), `\/`))
	}
	ours := clean(dir)
	for _, c := range copies {
		if c.path == "" {
			continue
		}
		// Путь с нерасшифрованными байтами сравнивать нельзя: считаем, что это
		// наша же копия, иначе пользователь получает ложное «другая папка».
		if !utf8.ValidString(c.path) {
			return ""
		}
		if clean(filepath.Dir(c.path)) != ours {
			return filepath.Dir(c.path)
		}
	}
	return ""
}

// runningInstance проверяет, создан ли уже мьютекс единственного экземпляра
// (то же имя, что использует JBVPN.exe).
func runningInstance() (already, known bool) {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	create := k32.NewProc("CreateMutexW")
	name, err := windows.UTF16PtrFromString(`Local\JBVPN.Client.SingleInstance`)
	if err != nil {
		return false, false
	}
	h, _, callErr := create.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return false, false
	}
	defer windows.CloseHandle(windows.Handle(h))
	// ERROR_ALREADY_EXISTS == 183
	return callErr == windows.Errno(183), true
}

func freeBytes(dir string) (uint64, bool) {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	proc := k32.NewProc("GetDiskFreeSpaceExW")
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var freeAvail, total, totalFree uint64
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&totalFree)))
	if r == 0 {
		return 0, false
	}
	return freeAvail, true
}

// OtherCopyDir — папка уже запущенной копии JBVPN.exe, если она запущена не
// из нашей папки (типичный случай: установленная версия в Program Files и
// распакованная portable-сборка). Пустая строка — посторонней копии нет.
func OtherCopyDir(dir string) string {
	return otherDirCopy(runningCopies(), dir)
}
