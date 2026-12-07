package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return "."
	}
	return p
}

func exeDir() string { return filepath.Dir(exePath()) }

// findCore — путь к ядру Xray рядом с программой (или в подпапке core).
//
// На Windows 7/8/8.1 используется отдельное ядро xray7.exe: современные
// сборки Xray собираются Go 1.22+ и на «семёрке» не запускаются, а сборка
// xray7 сделана Go 1.20 (последняя версия тулчейна с поддержкой Windows 7).
func findCore() string {
	var candidates []string
	if legacyWindows() {
		candidates = []string{
			filepath.Join(exeDir(), "xray7.exe"),
			filepath.Join(exeDir(), "core", "xray7.exe"),
		}
	}
	candidates = append(candidates,
		filepath.Join(exeDir(), "xray.exe"),
		filepath.Join(exeDir(), "core", "xray.exe"),
	)
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// findSingBox ищет второе ядро (sing-box) рядом с программой: оно нужно
// только для раздельного туннелирования по приложениям.
func findSingBox() string {
	candidates := []string{
		filepath.Join(exeDir(), "sing-box.exe"),
		filepath.Join(exeDir(), "core", "sing-box.exe"),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// winVersion возвращает major/minor/build текущей Windows.
func winVersion() (uint32, uint32, uint32) {
	v := windows.RtlGetVersion()
	if v == nil {
		return 0, 0, 0
	}
	return v.MajorVersion, v.MinorVersion, v.BuildNumber
}

// legacyWindows — Windows 7 SP1, Windows 8 и 8.1 (major < 10).
//
// Там доступен только режим системного прокси: встроенный TUN в Xray требует
// Go 1.22+, а такие бинарники на Windows 7 не работают. Прокси-режим
// (127.0.0.1:10808) полностью рабочий и не требует прав администратора.
func legacyWindows() bool {
	major, _, _ := winVersion()
	return major > 0 && major < 10
}

// win7WithoutSP1 — Windows 7 без пакета обновлений 1: Go требует SP1,
// без него программа не запустится вовсе.
func win7WithoutSP1() bool {
	major, minor, build := winVersion()
	return major == 6 && minor == 1 && build > 0 && build < 7601
}

// winName — человекочитаемое имя версии для журнала и интерфейса.
func winName() string {
	major, minor, build := winVersion()
	switch {
	case major == 6 && minor == 1:
		return fmt.Sprintf("Windows 7 (build %d)", build)
	case major == 6 && minor == 2:
		return fmt.Sprintf("Windows 8 (build %d)", build)
	case major == 6 && minor == 3:
		return fmt.Sprintf("Windows 8.1 (build %d)", build)
	case major == 10 && build >= 22000:
		return fmt.Sprintf("Windows 11 (build %d)", build)
	case major == 10:
		return fmt.Sprintf("Windows 10 (build %d)", build)
	default:
		return fmt.Sprintf("Windows %d.%d (build %d)", major, minor, build)
	}
}

func isElevated() bool {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return false
	}
	defer tok.Close()
	return tok.IsElevated()
}

// proxyPointsToUs — в HKCU включён системный прокси на наш локальный порт.
// Так выглядит настройка, оставшаяся после аварийного завершения программы:
// ядра уже нет, а Windows по-прежнему шлёт весь трафик на 127.0.0.1:10808,
// и у человека «пропадает интернет».
func proxyPointsToUs() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return false
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil {
		return false
	}
	return strings.Contains(server, "127.0.0.1:10808") || strings.Contains(server, "localhost:10808")
}

// clearStaleSystemProxy снимает настройку прокси, оставшуюся от прошлого
// запуска. Вызывается на старте до поднятия ядра и возвращает true, если
// настройка действительно была снята (это пишется в журнал).
func clearStaleSystemProxy() bool {
	if !proxyPointsToUs() {
		return false
	}
	if err := setSystemProxy(false, ""); err != nil {
		log.Printf("не удалось снять зависший системный прокси: %v", err)
		return false
	}
	return true
}

// anyCoreRunning — есть ли в папке программы живой процесс одного из ядер.
// killCoreProcesses сам по себе переживёт отсутствие процессов, но каждый
// вызов поднимает PowerShell (~0,4 с); чтобы не платить это на каждом старте,
// сначала спрашиваем, есть ли что убивать.
func anyCoreRunning() bool {
	dir := strings.ReplaceAll(exeDir(), "'", "''")
	ps := "(Get-Process -Name xray,xray7,sing-box -ErrorAction SilentlyContinue | " +
		"Where-Object { $_.Path -and ($_.Path -like '" + dir + "\\*') } | Measure-Object).Count"
	out, err := runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	if err != nil {
		return false
	}
	n := strings.TrimSpace(out)
	return n != "" && n != "0"
}

// cleanStaleTun убирает остатки раздельного туннеля от аварийно закрытого
// прошлого запуска. Живой sing-box.exe держит адаптер JBVPN и перехватывает
// DNS всей системы, но его выход — локальный SOCKS Xray на 127.0.0.1:10809 —
// уже мёртв. Резолвинг падает на каждом имени, и интернета нет ещё до
// нажатия «Подключить»; в 1.9.9 это выглядело как поток «dial tcp
// 127.0.0.1:10809: connectex: … refused» и «программа не загрузилась»
// (её собственные запросы к серверу тоже не резолвились).
// Вызывается один раз на старте, после проверки единственного экземпляра.
func cleanStaleTun() bool {
	exe := filepath.Join(exeDir(), "xray.exe")
	adapter := tunAdapterExists("JBVPN")
	if !adapter && !anyCoreRunning() {
		return false
	}
	killCoreProcesses(exe)
	deleteTunAdapter("JBVPN")
	return true
}

// setSystemProxy включает/выключает системный HTTP(S)-прокси в HKCU.
func setSystemProxy(enable bool, addr string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if enable {
		if err := k.SetDWordValue("ProxyEnable", 1); err != nil {
			return err
		}
		if err := k.SetStringValue("ProxyServer", addr); err != nil {
			return err
		}
		_ = k.SetStringValue("ProxyOverride", "localhost;127.*;10.*;172.16.*;172.17.*;172.18.*;172.19.*;172.20.*;172.21.*;172.22.*;172.23.*;172.24.*;172.25.*;172.26.*;172.27.*;172.28.*;172.29.*;172.30.*;172.31.*;192.168.*;<local>")
	} else {
		if err := k.SetDWordValue("ProxyEnable", 0); err != nil {
			return err
		}
		_ = k.DeleteValue("ProxyServer")
	}
	notifyProxyChange()
	return nil
}

var (
	wininet            = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOpt = wininet.NewProc("InternetSetOptionW")
)

func notifyProxyChange() {
	const (
		internetOptionSettingsChanged = 39
		internetOptionRefresh         = 37
	)
	_, _, _ = procInternetSetOpt.Call(0, internetOptionSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOpt.Call(0, internetOptionRefresh, 0, 0)
}

var mutexHandle windows.Handle

const taskName = "JBVPN Client"

// setAutostart создаёт/удаляет задачу планировщика с наивысшими правами,
// чтобы при входе в систему VPN поднимался без запроса UAC.
func setAutostart(enable bool) error {
	if enable {
		cmd := exec.Command("schtasks", "/Create", "/TN", taskName, "/TR", `"`+exePath()+`" --minimized`, "/SC", "ONLOGON", "/RL", "HIGHEST", "/F")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks: %s", string(out))
		}
		return nil
	}
	cmd := exec.Command("schtasks", "/Delete", "/TN", taskName, "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	_ = cmd.Run()
	return nil
}

func autostartEnabled() bool {
	cmd := exec.Command("schtasks", "/Query", "/TN", taskName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Run() == nil
}

func openURL(u string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

// singleInstance — true, если это первый запуск (мьютекс удерживается процессом).
func singleInstance() bool {
	// Ждём освобождения имени: при перезапуске с UAC старый экземпляр
	// закрывает мьютекс перед ShellExecute, но новая копия может стартовать
	// на доли секунды раньше. Раньше из-за гонки новая копия считала себя
	// «второй», молча выходила — и после закрытия старой не оставалось ничего.
	const name = `Local\JBVPN.Client.SingleInstance`
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		h, already, err := createNamedMutex(name)
		if err != nil {
			// Не смогли создать мьютекс (политики, права) — не блокируем запуск.
			log.Printf("мьютекс: %v — продолжаю без проверки единственного экземпляра", err)
			return true
		}
		if !already {
			mutexHandle = h // держим хендл до конца процесса
			return true
		}
		_ = windows.CloseHandle(h)
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(150 * time.Millisecond)
	}
}

var procCreateMutexW = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreateMutexW")

// createNamedMutex создаёт (или открывает) именованный мьютекс и честно
// сообщает ERROR_ALREADY_EXISTS: обычная обёртка windows.CreateMutex теряет
// этот код, когда хендл получен успешно.
func createNamedMutex(name string) (windows.Handle, bool, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	r0, _, e1 := syscall.SyscallN(procCreateMutexW.Addr(), 0, 0, uintptr(unsafe.Pointer(n)))
	if r0 == 0 {
		return 0, false, e1
	}
	return windows.Handle(r0), e1 == windows.ERROR_ALREADY_EXISTS, nil
}

// showInstanceEvent — именованное событие «покажи окно» между экземплярами.
const (
	showEventName = `Local\JBVPN.Client.Show`
	ackEventName  = `Local\JBVPN.Client.Ack`
)

// notifyExistingInstance просит уже запущенный экземпляр показать окно.
// Возвращает false, если событие не открылось (экземпляр завис или мёртв).
func notifyExistingInstance() bool {
	name, _ := windows.UTF16PtrFromString(showEventName)
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE|windows.SYNCHRONIZE, false, name)
	if err != nil {
		return false
	}
	_ = windows.SetEvent(h)
	_ = windows.CloseHandle(h)
	return true
}

// waitShowAck ждёт, пока работающий экземпляр подтвердит показ окна.
func waitShowAck(d time.Duration) bool {
	name, _ := windows.UTF16PtrFromString(ackEventName)
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE|windows.SYNCHRONIZE, false, name)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ms := uint32(d / time.Millisecond)
	if st, err := windows.WaitForSingleObject(h, ms); err != nil || st != windows.WAIT_OBJECT_0 {
		return false
	}
	return true
}

// watchShowEvent ждёт сигнала от повторного запуска и показывает окно.
func watchShowEvent(show func()) {
	name, _ := windows.UTF16PtrFromString(showEventName)
	// ERROR_ALREADY_EXISTS — не ошибка: хендл валиден (объект остался от
	// предыдущего запуска, но новый экземпляр уже единственный).
	h, err := windows.CreateEvent(nil, 0, 0, name) // auto-reset
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		log.Printf("watchShowEvent: CreateEvent: %v", err)
		return
	}
	ackName, _ := windows.UTF16PtrFromString(ackEventName)
	ack, err := windows.CreateEvent(nil, 0, 0, ackName)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		log.Printf("watchShowEvent: CreateEvent(ack): %v", err)
		ack = 0
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("watchShowEvent: падение: %v\n%s", r, debug.Stack())
			}
		}()
		for {
			if st, err := windows.WaitForSingleObject(h, windows.INFINITE); err != nil || st != windows.WAIT_OBJECT_0 {
				return
			}
			show()
			if ack != 0 {
				_ = windows.SetEvent(ack)
			}
		}
	}()
}

// osVersion возвращает версию Windows для журнала.
func osVersion() string {
	v := windows.RtlGetVersion()
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}

// fatalBox показывает модальное окно с ошибкой без зависимости от walk
// (нужно, когда окно ещё не создано и обычный лог никуда не виден).
func fatalBox(text string) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	mb := user32.NewProc("MessageBoxW")
	title, _ := windows.UTF16PtrFromString("JB VPN")
	msg, _ := windows.UTF16PtrFromString(text)
	_, _, _ = mb.Call(0, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 0x10)
}

// releaseInstance отпускает мьютекс, чтобы перезапущенный экземпляр
// (например, с правами администратора) не принял нас за уже работающих.
func releaseInstance() {
	if mutexHandle != 0 {
		_ = windows.CloseHandle(mutexHandle)
		mutexHandle = 0
	}
}

// runAsAdmin запускает этот же exe с повышением прав (UAC) и доп. аргументами.
func runAsAdmin(extra string) error {
	verb, _ := windows.UTF16PtrFromString("runas")
	exe, _ := windows.UTF16PtrFromString(exePath())
	args, _ := windows.UTF16PtrFromString(extra)
	dir, _ := windows.UTF16PtrFromString(exeDir())
	return windows.ShellExecute(0, verb, exe, args, dir, windows.SW_SHOWNORMAL)
}

// ensureOnScreen переносит окно в видимую область: если оно открылось за
// границей экрана (сменился монитор/масштаб), пользователь видит только
// мелькнувший значок в панели задач и решает, что программа закрылась.
func ensureOnScreen(mw *walk.MainWindow) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("ensureOnScreen: %v", r)
		}
	}()
	if mw == nil {
		return
	}
	b := mw.Bounds()
	if b.Width <= 0 || b.Height <= 0 {
		return
	}
	var mi win.MONITORINFO
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	hmon := win.MonitorFromWindow(win.HWND(mw.Handle()), win.MONITOR_DEFAULTTONEAREST)
	if hmon == 0 || !win.GetMonitorInfo(hmon, &mi) {
		return
	}
	r := mi.RcWork
	left, top := int(r.Left), int(r.Top)
	right, bottom := int(r.Right), int(r.Bottom)
	// Видимой считается хотя бы четверть окна внутри рабочей области монитора.
	visW := minInt(b.X+b.Width, right) - maxInt(b.X, left)
	visH := minInt(b.Y+b.Height, bottom) - maxInt(b.Y, top)
	if visW > b.Width/2 && visH > b.Height/2 {
		return
	}
	x := left + (right-left-b.Width)/2
	y := top + (bottom-top-b.Height)/2
	if x < left {
		x = left
	}
	if y < top {
		y = top
	}
	_ = mw.SetX(x)
	_ = mw.SetY(y)
	log.Printf("окно было за пределами экрана (%d,%d) — отцентрировано в %d,%d", b.X, b.Y, x, y)
}

// openInExplorer открывает проводник с выделенным файлом (для --diag).
func openInExplorer(path string) {
	file, _ := windows.UTF16PtrFromString("explorer.exe")
	params, _ := windows.UTF16PtrFromString(`/select,"` + path + `"`)
	dir, _ := windows.UTF16PtrFromString(exeDir())
	_ = windows.ShellExecute(0, nil, file, params, dir, windows.SW_SHOWNORMAL)
}

// minInt/maxInt — вместо встроенных min/max (появились в Go 1.21,
// а сборка под Windows 7 требует Go 1.20).
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// looksLikeAlreadyInit — ядро упало потому, что виртуальный адаптер/сессия
// TUN уже заняты (обычно остался процесс xray.exe от прошлого запуска или
// не удалился адаптер JBVPN после аварийного закрытия).
func looksLikeAlreadyInit(s string) bool {
	l := strings.ToLower(s)
	for _, m := range []string{
		"already initialized",
		"already been completed",
		"register rings",
		"0x000004df",
		"already registered",
		"инициализации",
		// Wintun: адаптер от прошлого запуска остался в системе.
		// 0xC0000035 / B7 — «файл уже существует» при создании адаптера,
		// 0x102 — таймаут ожидания устройства после создания.
		"already exists",
		"уже существует",
		"0xc0000035",
		"0x000000b7",
		"waiting for device query",
		"0x00000102",
		// Wintun: адаптер создан, но драйвер ещё не отдал устройство.
		// ERROR_NOT_READY (21) — «The device is not ready for use».
		// Раньше этот случай не считался повторяемым, и раздельный туннель
		// сразу падал в резервный WS/TLS (жалоба 02.11.2026 22:59).
		"device is not ready",
		"not ready for use",
		"устройство не готово",
		"0x00000015",
	} {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

// isTunNotReady — адаптер Wintun создан, но драйвер ещё не отдал
// устройство (ERROR_NOT_READY, «The device is not ready for use»).
// Это гонка старта, а не сломанный конфиг: лечится паузой и повтором.
// Раньше такой случай не считался повторяемым, и раздельный туннель сразу
// падал в резервный WS/TLS (жалоба 02.11.2026 22:59).
func isTunNotReady(s string) bool {
	l := strings.ToLower(s)
	for _, m := range []string{
		"device is not ready",
		"not ready for use",
		"устройство не готово",
		"0x00000015",
	} {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

// killCoreProcesses завершает все наши ядра из папки программы: xray, xray7
// и sing-box. Используется на старте подключения, когда всё равно поднимаем
// связку заново.
func killCoreProcesses(exe string) {
	killProcessInDir(exe, "xray", "xray7", "sing-box")
}

// killSingBox гасит ТОЛЬКО sing-box. Это важно при повторной попытке TUN:
// раньше здесь вызывался общий killCoreProcesses, который заодно убивал
// Xray-транспорт. sing-box поднимался заново и честно пытался выйти в
// 127.0.0.1:10809, а там уже никого не было — отсюда лавина
// «connectex: No connection could be made … actively refused» в 1.9.10.
func killSingBox(exe string) {
	killProcessInDir(exe, "sing-box")
}

// killProcessInDir завершает процессы с указанными именами, запущенные из
// папки exe. WaitForExit дожидается фактической смерти процесса: только тогда
// Wintun отпускает устройство JBVPN.
func killProcessInDir(exe string, names ...string) {
	if strings.TrimSpace(exe) == "" || len(names) == 0 {
		return
	}
	dir := strings.ReplaceAll(filepath.Dir(exe), "'", "''")
	list := strings.Join(names, ",")
	// Раньше здесь был Get-Process … | Where-Object { $_.Path … }. На 1.9.10 это
	// молча ломалось: обращение к .Path у чужого процесса даёт ошибку, скрипт
	// завершался с кодом 1, не убив никого — в журнале оставалось
	// «killProcessInDir(xray,xray7,sing-box): exit status 1», sing-box
	// продолжал держать TUN, и интернета не было уже на старте.
	// Теперь список берём через CIM (ExecutablePath не бросает исключений),
	// гасим по одному и ждём, пока процессов не останется вовсе.
	var wql []string
	for _, n := range names {
		wql = append(wql, "Name='"+n+".exe'")
	}
	ps := "$d = '" + dir + "'; " +
		"$f = \"" + strings.Join(wql, " OR ") + "\"; " +
		"$n = 0; " +
		"for ($i = 0; $i -lt 25; $i++) { " +
		"$p = @(Get-CimInstance Win32_Process -Filter $f -ErrorAction SilentlyContinue | " +
		"Where-Object { $_.ExecutablePath -and $_.ExecutablePath.ToLower().StartsWith($d.ToLower()) }); " +
		"if ($p.Count -eq 0) { break }; " +
		"foreach ($x in $p) { try { Stop-Process -Id $x.ProcessId -Force -ErrorAction Stop; $n++ } catch { } }; " +
		"Start-Sleep -Milliseconds 120 }; " +
		"Write-Output ('killed=' + $n)"
	out, err := runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	res := strings.TrimSpace(out)
	if err != nil {
		log.Printf("killProcessInDir(%s): %v (%s)", list, err, res)
	} else if res != "" && res != "killed=0" {
		log.Printf("killProcessInDir(%s): %s", list, res)
	}
	time.Sleep(150 * time.Millisecond)
}

// tunAdapterExists — виден ли системе сетевой интерфейс с таким именем.
// netsh показывает только «живые» интерфейсы; осиротевший адаптер Wintun
// часто висит скрытым («нет устройства») — его видит только PowerShell.
// Такой адаптер тоже надо удалять: иначе Wintun падает с «файл уже
// существует», что и случилось на первой попытке в 1.9.8.
func tunAdapterExists(name string) bool {
	q := exec.Command("netsh", "interface", "show", "interface", "name="+name)
	q.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if _, err := q.CombinedOutput(); err == nil {
		return true
	}
	ps := "(Get-NetAdapter -IncludeHidden -Name '" + name + "' -ErrorAction SilentlyContinue | Measure-Object).Count"
	out, err := runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	if err != nil {
		return false
	}
	n := strings.TrimSpace(out)
	return n != "" && n != "0"
}

// deleteTunAdapter убирает осиротевший адаптер Wintun, который держит ядро.
// Требует прав администратора; ошибки игнорируются (адаптера может не быть).
func deleteTunAdapter(name string) {
	// Сначала проверяем, есть ли такой интерфейс: без этого netsh на каждом
	// подключении писал в журнал ошибку «элемент не найден» и пугал людей.
	if !tunAdapterExists(name) {
		return
	}
	_, _ = runHiddenOut("netsh", "interface", "delete", "interface", "name="+name)
	// Удаление асинхронное: адаптер какое-то время ещё виден системе, и
	// ядро, запущенное сразу, получает «файл уже существует». Ждём, пока
	// netsh перестанет его показывать.
	for i := 0; i < 20; i++ {
		if !tunAdapterExists(name) {
			log.Printf("deleteTunAdapter(%s): ok", name)
			time.Sleep(150 * time.Millisecond)
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	// netsh не справился (адаптер в состоянии «нет устройства») — пробуем
	// через диспетчер сетевых адаптеров, он умеет убирать такие записи.
	_, _ = runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Remove-NetAdapter -Name '"+name+"' -IncludeHidden -Confirm:$false -ErrorAction SilentlyContinue")
	for i := 0; i < 10; i++ {
		if !tunAdapterExists(name) {
			log.Printf("deleteTunAdapter(%s): ok (NetAdapter)", name)
			time.Sleep(150 * time.Millisecond)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Последний рубеж: адаптер Wintun может висеть как «призрачное» PnP-
	// устройство, которого netsh и Remove-NetAdapter не видят. Убираем само
	// устройство — после этого Wintun создаёт JBVPN с нуля.
	_, _ = runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-PnpDevice -Class Net -ErrorAction SilentlyContinue | "+
			"Where-Object { $_.FriendlyName -like '*"+name+"*' } | "+
			"Remove-PnpDevice -Confirm:$false -ErrorAction SilentlyContinue")
	for i := 0; i < 15; i++ {
		if !tunAdapterExists(name) {
			log.Printf("deleteTunAdapter(%s): ok (PnP)", name)
			time.Sleep(200 * time.Millisecond)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Удалить не вышло (адаптер держит живой процесс или залипшее PnP-устройство).
	// Тогда хотя бы отключаем его: пока TUN включён, он перехватывает весь
	// трафик и DNS, и программа не может достучаться до сервера — в 1.9.11 это
	// выглядело как «нет связи с сервером» и «не даёт войти в личный кабинет».
	// Отключённый адаптер трафик не трогает, интернет возвращается.
	_, _ = runHiddenOut("netsh", "interface", "set", "interface", "name="+name, "admin=disabled")
	_, _ = runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Disable-NetAdapter -Name '"+name+"' -IncludeHidden -Confirm:$false -ErrorAction SilentlyContinue")
	time.Sleep(300 * time.Millisecond)
	if tunAdapterExists(name) {
		log.Printf("deleteTunAdapter(%s): удалить не удалось, адаптер ОТКЛЮЧЁН", name)
	} else {
		log.Printf("deleteTunAdapter(%s): ok (после отключения)", name)
	}
}

// tunAdapterState — есть ли наш Wintun-адаптер и включён ли он.
// Спрашиваем WMI (Win32_NetworkAdapter.NetEnabled): это флаг, а не текст,
// поэтому результат одинаков на русской и английской Windows — netsh же
// печатает «Отключено»/«Disabled», и разбирать его нельзя.
func tunAdapterState(name string) (exists, enabled bool) {
	// Фильтр -Filter у Win32_NetworkAdapter на части сборок не срабатывает,
	// поэтому берём список и отбираем по NetConnectionID. На Windows 7 с
	// PowerShell 2.0 Get-CimInstance отсутствует — там Get-WmiObject.
	cmd := "if ($PSVersionTable.PSVersion.Major -ge 3) { $a = Get-CimInstance Win32_NetworkAdapter -ErrorAction SilentlyContinue }" +
		" else { $a = Get-WmiObject Win32_NetworkAdapter -ErrorAction SilentlyContinue }; " +
		"$a = @($a | Where-Object { $_.NetConnectionID -eq '" + name + "' }); " +
		"if ($a.Count -gt 0) { if (@($a | Where-Object { $_.NetEnabled }).Count -gt 0) { 'ON' } else { 'OFF' } }"
	out, err := runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command", cmd)
	if err != nil {
		return tunAdapterExists(name), true
	}
	switch strings.TrimSpace(out) {
	case "ON":
		return true, true
	case "OFF":
		return true, false
	}
	return tunAdapterExists(name), true
}

// freeTunAdapter готовит адаптер к новому подключению.
//
// 1.9.12 в крайнем случае не удаляла, а ОТКЛЮЧАЛА адаптер («чтобы вернуть
// интернет»). После этого Wintun видит устройство, но получает
// «The device is not ready for use», и режим VPN не поднимается уже никогда:
// окно пишет «раздельный туннель не поднялся» и уходит на резервный WS/TLS.
// Поэтому отключённый адаптер сначала включаем, а потом удаляем.
func freeTunAdapter(name string) {
	if !tunAdapterExists(name) {
		return
	}
	if exists, enabled := tunAdapterState(name); exists && !enabled {
		log.Printf("tunAdapter(%s): остался ОТКЛЮЧЁННЫМ от прошлой сессии — включаю", name)
		_, _ = runHiddenOut("netsh", "interface", "set", "interface", "name="+name, "admin=enabled")
		_, _ = runHiddenOut("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"Enable-NetAdapter -Name '"+name+"' -IncludeHidden -Confirm:$false -ErrorAction SilentlyContinue")
		time.Sleep(400 * time.Millisecond)
	}
	deleteTunAdapter(name)
}

// unblockOwnFiles снимает с exe/dll рядом с программой метку «скачано из
// интернета» (поток Zone.Identifier). Из-за неё Windows отвечает «Не удалось
// открыть файл» на JBVPN-Check.exe из распакованного архива, а Defender
// иногда отправляет свежие сборки в карантин. Вызывается один раз на старте.
func unblockOwnFiles() int {
	dir := exeDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		low := strings.ToLower(e.Name())
		if !strings.HasSuffix(low, ".exe") && !strings.HasSuffix(low, ".dll") {
			continue
		}
		ptr, err := syscall.UTF16PtrFromString(filepath.Join(dir, e.Name()) + ":Zone.Identifier")
		if err != nil {
			continue
		}
		if err := syscall.DeleteFile(ptr); err == nil {
			n++
		}
	}
	return n
}

// ---------- маршруты TUN ----------

// defaultGatewayIP достаёт адрес шлюза текущего маршрута по умолчанию.
// Нужен, чтобы вернуть прямой маршрут до узла ДО перевода 0.0.0.0/0 в TUN:
// иначе ядро пойдёт к серверу через собственный туннель и зациклится.
func defaultGatewayIP() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runHiddenOutCtx(ctx, "route", "print", "-4")
	if err != nil && len(out) == 0 {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "0.0.0.0" && f[1] == "0.0.0.0" {
			// Строка маршрута: сеть маска шлюз интерфейс метрика
			if gw := f[2]; gw != "" && gw != "172.19.0.1" && gw != "On-link" && net.ParseIP(gw) != nil {
				return gw
			}
		}
	}
	return ""
}

// addTunRoutes прокладывает маршруты вручную: прямой маршрут до узла через
// прежний шлюз, затем 0.0.0.0/0 в туннель и DNS на адаптере.
// Нужны права администратора; вызывается только если ядро само не справилось.
func addTunRoutes(serverIP string) error {
	// Ядро могло уже всё сделать само (маршрут «на интерфейс» или через
	// шлюз). Тогда второй маршрут только мешает: Windows выбирает запись с
	// меньшей метрикой, и часть трафика уходит не туда.
	if tunDefaultRoute() == nil {
		return nil
	}
	gw := tunGateway
	orig := defaultGatewayIP()
	if orig == "" {
		return fmt.Errorf("не найден исходный шлюз по умолчанию")
	}
	if serverIP != "" {
		// /32 через прежний шлюз — самая специфичная запись, она всегда
		// выигрывает у 0.0.0.0/0.
		runHidden("route", "delete", serverIP)
		if out, err := runHiddenOut("route", "add", serverIP, "mask", "255.255.255.255", orig, "metric", "1"); err != nil {
			if !routeExists(out) {
				return fmt.Errorf("маршрут до узла: %v (%s)", err, out)
			}
		}
	}
	if out, err := runHiddenOut("route", "add", "0.0.0.0", "mask", "0.0.0.0", gw, "metric", "1"); err != nil {
		// «Объект уже существует» — маршрут уже есть, это не ошибка.
		if !routeExists(out) {
			return fmt.Errorf("маршрут по умолчанию: %v (%s)", err, out)
		}
	}
	// DNS на адаптере: без него система не резолвит имена даже при живом TUN.
	// netsh на «странном» адаптере может думать десятки секунд, поэтому
	// ограничиваем его по времени — подключение из-за DNS-настройки не виснет.
	setTunDNS("1.1.1.1")
	return nil
}

// routeExists — route.exe сообщает об уже существующем маршруте как об
// ошибке, хотя фактически маршрут на месте.
func routeExists(out string) bool {
	l := strings.ToLower(out)
	return strings.Contains(l, "already exists") || strings.Contains(l, "уже существует")
}

// setTunDNS ставит DNS на адаптер туннеля, не давая netsh подвесить запуск.
func setTunDNS(server string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "netsh", "interface", "ipv4", "set", "dnsservers",
		"name="+tunAdapterName, "static", server, "primary")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("DNS адаптера TUN: %v (%s)", err, strings.TrimSpace(string(out)))
	}
}

// removeTunRoutes снимает маршруты, которые поставили мы (или ядро): после
// отключения они оставили бы систему без интернета.
func (a *App) removeTunRoutes() {
	ip := a.tunServerIP
	a.tunServerIP = ""
	if !isElevated() {
		return
	}
	runHidden("route", "delete", "0.0.0.0", "mask", "0.0.0.0", tunGateway)
	if ip != "" {
		runHidden("route", "delete", ip)
	}
}

const (
	tunGateway     = "172.19.0.1"
	tunAdapterName = "JBVPN"
)

// runHiddenOut запускает консольную команду без окна и возвращает её вывод.
func runHiddenOut(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// runHiddenOutCtx — как runHiddenOut, но с таймаутом контекста.
func runHiddenOutCtx(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// runHidden — то же, но ошибка не важна (например, маршрута уже нет).
func runHidden(name string, args ...string) {
	_, _ = runHiddenOut(name, args...)
}
