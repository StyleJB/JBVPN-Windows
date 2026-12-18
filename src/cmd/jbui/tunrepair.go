//go:build windows

package main

import (
	"context"
	"math/rand"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Имя виртуального адаптера, который создаёт Wintun. Оно же прописано в
// конфиге sing-box (core.BuildSingBoxChainedStack).
const tunIfaceName = "JBVPN"

// runHiddenC выполняется без консольного окна — оболочка GUI, окна не нужны.
func runHiddenC(name string, arg ...string) (string, error) {
	return runHiddenCTimeout(6*time.Second, name, arg...)
}

// runHiddenCTimeout — тот же запуск, но с жёстким лимитом. tasklist/taskkill
// могут зависнуть, если процесс ядра застрял в сетевом фильтре антивируса;
// без таймаута такой вызов вешает и проверку, и весь интерфейс.
func runHiddenCTimeout(d time.Duration, name string, arg ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, arg...)
	cmd.SysProcAttr = hideWindow()
	out, err := cmd.Output()
	return string(out), err
}

// tunAdapterExists — виден ли системе сетевой интерфейс с таким именем.
func tunAdapterExists(name string) bool {
	out, err := runHiddenC("netsh", "interface", "show", "interface", "name="+name)
	return err == nil && strings.Contains(out, name)
}

// tunAdapterInfo — есть ли адаптер и включён ли он. Флаг берём из WMI
// (NetEnabled), а не из текста netsh: netsh печатает «Отключено»/«Disabled»,
// и разбор зависит от языка Windows.
func tunAdapterInfo(name string) (exists, enabled bool) {
	ps := "if ($PSVersionTable.PSVersion.Major -ge 3) { $a = Get-CimInstance Win32_NetworkAdapter -ErrorAction SilentlyContinue }" +
		" else { $a = Get-WmiObject Win32_NetworkAdapter -ErrorAction SilentlyContinue }; " +
		"$a = @($a | Where-Object { $_.NetConnectionID -eq '" + name + "' }); " +
		"if ($a.Count -gt 0) { if (@($a | Where-Object { $_.NetEnabled }).Count -gt 0) { 'ON' } else { 'OFF' } }"
	out, err := runHiddenC("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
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

// tunDeviceInventory — всё, что Windows помнит про сетевые устройства:
// «Имя|Идентификатор». netsh показывает только подключённые адаптеры, а
// призраки (устройство удалили, отключили или оно скрыто) остаются в PnP —
// и именно они мешают Wintun создать адаптер с тем же именем.
func tunDeviceInventory() []string {
	// PresentOnly:$false — ключевой момент. Get-PnpDevice без него показывает
	// ТОЛЬКО подключённые устройства, а «призрак» (адаптер удалили/выключили,
	// устройство осталось в PnP) именно отсутствующий. Раньше призраки не
	// попадали в список: имя считалось свободным, Wintun падал с
	// ERROR_ALREADY_EXISTS, и клиент вслепую перебирал JBVPN2, JBVPN3…
	// На Windows 7/8 модуль PnpDevice отсутствует — там остаётся WMI.
	ps := "$o=@();" +
		"try { $o += @(Get-PnpDevice -Class Net -PresentOnly:$false -ErrorAction SilentlyContinue | ForEach-Object { \"$($_.FriendlyName)|$($_.InstanceId)\" }) } catch {};" +
		"if ($o.Count -eq 0) { try { $o += @(Get-WmiObject Win32_PnPEntity -ErrorAction SilentlyContinue | Where-Object { $_.PNPClass -eq 'Net' } | ForEach-Object { \"$($_.Name)|$($_.DeviceID)\" }) } catch {} };" +
		"try { $o += @(Get-CimInstance Win32_NetworkAdapter -ErrorAction SilentlyContinue | ForEach-Object { \"$($_.NetConnectionID)|$($_.DeviceID)\" }) } catch {};" +
		"$o"
	out, err := runHiddenC("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	if err != nil {
		return nil
	}
	lines := strings.Split(out, "\n")
	res := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			res = append(res, l)
		}
	}
	return res
}

// tunNameBusy — занято ли имя: видно в netsh или осталось в PnP.
func tunNameBusy(name string) bool {
	if tunAdapterExists(name) {
		return true
	}
	for _, l := range tunDeviceInventory() {
		if strings.Contains(l, name) {
			return true
		}
	}
	return false
}

// tunLeftoverNames — имена оставшихся адаптеров JBVPN*: и подключённых
// (netsh), и «призраков» из PnP. Их нужно убрать все, иначе имя в системе
// копится и на восьмой сессии заканчивается.
func tunLeftoverNames() []string {
	seen := map[string]bool{}
	var res []string
	add := func(n string) {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			return
		}
		rest := strings.TrimPrefix(n, tunIfaceName)
		if rest == n { // не наш адаптер
			return
		}
		for _, r := range rest {
			if r < '0' || r > '9' {
				return
			}
		}
		seen[n] = true
		res = append(res, n)
	}
	for _, l := range tunDeviceInventory() {
		parts := strings.SplitN(l, "|", 2)
		add(parts[0])
	}
	if out, err := runHiddenC("netsh", "interface", "show", "interface"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			for _, f := range strings.Fields(line) {
				add(f)
			}
		}
	}
	return res
}

// repairAllTunAdapters убирает все оставшиеся адаптеры JBVPN*, а не только
// выбранный: иначе при каждом подключении имя сдвигается на следующее.
func repairAllTunAdapters() string { return repairAllTunAdaptersExcept("") }

// repairAllTunAdaptersExcept не трогает адаптер, который сейчас используется
// новым подключением: фоновая уборка не должна удалить живой TUN.
func repairAllTunAdaptersExcept(skip string) string {
	var msgs []string
	for _, n := range tunLeftoverNames() {
		if n == skip {
			continue
		}
		if msg := repairTunAdapter(n); msg != "" {
			msgs = append(msgs, n+": "+msg)
		}
	}
	return strings.Join(msgs, "; ")
}

// freshTunName даёт новое имя практически для каждой сессии. Проверка
// tunNameBusy может не увидеть «призрак» в PnP, если PowerShell/netsh
// недоступны; поэтому даже при ложном «свободно» новое имя не совпадёт с
// остатком прошлой сессии и Wintun не упадёт с ERROR_ALREADY_EXISTS.
func freshTunName() string {
	// Не проверяем имя через PowerShell/netsh: каждый такой вызов — секунды,
	// а «призрак» Wintun всё равно может не отображаться. Берём уникальное
	// 5-значное имя; если оно всё же занято, sing-box сообщит ERROR_ALREADY_EXISTS
	// и retry возьмёт следующее. Это заметно ускоряет подключение.
	//
	// Важно: rand, а не UnixNano()%90000. Часы Windows обновляются квантами,
	// и остаток по модулю давал всего несколько разных имён — они совпадали
	// с «призраками» прошлых сессий, и Wintun зависал на создании адаптера.
	return tunIfaceName + strconv.Itoa(10000+rand.Intn(90000))
}

// pickTunName выбирает свободное имя адаптера. Если JBVPN занят призраком,
// берём JBVPN2, JBVPN3 и далее: новый адаптер создаётся без конфликта, а
// старый никому не мешает.
func pickTunName() string {
	if !tunNameBusy(tunIfaceName) {
		return tunIfaceName
	}
	for i := 2; i <= 8; i++ {
		n := tunIfaceName + strconv.Itoa(i)
		if !tunNameBusy(n) {
			return n
		}
	}
	return tunIfaceName
}

// nextTunName — следующее имя после текущего, если его тоже заняли.
func nextTunName(cur string) string {
	base := tunIfaceName
	start := 3
	if strings.HasPrefix(cur, base) {
		if v, err := strconv.Atoi(strings.TrimPrefix(cur, base)); err == nil && v >= 2 {
			start = v + 1
		}
	}
	for i := start; i <= 12; i++ {
		n := base + strconv.Itoa(i)
		if !tunNameBusy(n) {
			return n
		}
	}
	return ""
}

// repairTunAdapter убирает адаптер JBVPN, оставшийся от прошлой сессии.
//
// Если такой адаптер уже есть, Wintun не создаёт свой, а открывает чужой:
// у отключённого или «призрачного» устройства открытие тянется десятками
// секунд (sing-box пишет "open interface take too much time to finish!"),
// и локальный порт не успевает подняться — подключение падает на таймауте.
// Поэтому перед стартом TUN адаптер полностью удаляем: netsh → Remove-NetAdapter
// → Remove-PnpDevice. Если удалить не вышло, хотя бы включаем.
func repairTunAdapter(name string) string {
	if !tunNameBusy(name) {
		return ""
	}
	_, enabled := tunAdapterInfo(name)
	state := "включён"
	if !enabled {
		state = "БЫЛ ОТКЛЮЧЁН"
	}

	_, _ = runHiddenC("netsh", "interface", "delete", "interface", "name="+name)
	_, _ = runHiddenC("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Remove-NetAdapter -Name '"+name+"' -IncludeHidden -Confirm:$false -ErrorAction SilentlyContinue")
	// Призрак живёт не в netsh, а в PnP: у него пустой NetConnectionID, поэтому
	// Remove-NetAdapter его не берёт. Удаляем само устройство по InstanceId.
	for _, inst := range tunPnpInstances(name) {
		_, _ = runHiddenC("pnputil", "/remove-device", inst)
	}
	_, _ = runHiddenC("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-PnpDevice -Class Net -ErrorAction SilentlyContinue | "+
			"Where-Object { $_.FriendlyName -like '*"+name+"*' -or $_.InstanceId -like '*"+name+"*' } | "+
			"Remove-PnpDevice -Confirm:$false -ErrorAction SilentlyContinue")

	// Удаление устройства в PnP не мгновенное, но и проверять его чаще, чем раз
	// в секунду, смысла нет: каждая проверка — это запуск PowerShell. Три
	// попытки держат худший случай в пределах ~6 секунд.
	for i := 0; i < 3; i++ {
		time.Sleep(700 * time.Millisecond)
		if !tunNameBusy(name) {
			return "прошлый адаптер (" + state + ") удалён"
		}
	}

	if _, en := tunAdapterInfo(name); !en {
		_, _ = runHiddenC("netsh", "interface", "set", "interface", "name="+name, "admin=enabled")
		_, _ = runHiddenC("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"Enable-NetAdapter -Name '"+name+"' -IncludeHidden -Confirm:$false -ErrorAction SilentlyContinue")
		time.Sleep(500 * time.Millisecond)
		return "прошлый адаптер (" + state + ") удалить не удалось — включён"
	}
	return "прошлый адаптер (" + state + ") удалить не удалось"
}

// tunPnpInstances — InstanceId устройств PnP, чьё имя совпадает с адаптером.
func tunPnpInstances(name string) []string {
	var res []string
	for _, l := range tunDeviceInventory() {
		parts := strings.SplitN(l, "|", 2)
		if len(parts) != 2 {
			continue
		}
		if strings.Contains(parts[0], name) || strings.Contains(parts[1], name) {
			if inst := strings.TrimSpace(parts[1]); inst != "" {
				res = append(res, inst)
			}
		}
	}
	return res
}

// killStaleCores закрывает ядра, оставшиеся от прошлой сессии: живой
// sing-box.exe держит адаптер открытым, и новый процесс не может ни создать
// его, ни занять порт.
func killStaleCores() {
	// Только sing-box: эта функция вызывается уже после старта xray-транспорта
	// (перед созданием TUN) и не должна убивать свежий xray.exe.
	_, _ = runHiddenCTimeout(3*time.Second, "taskkill", "/IM", "sing-box.exe", "/F")
	waitNoProcess("sing-box.exe", 3*time.Second)
}

// killStaleXray вызывается только до запуска нового транспорта — при
// отключении/в начале connect. Убивать xray после spawn нельзя.
// false означает, что процесс не исчез: он завис, и новый транспорт
// запускать бессмысленно — нужен перезапуск Windows.
func killStaleXray() bool {
	_, _ = runHiddenCTimeout(3*time.Second, "taskkill", "/IM", "xray.exe", "/F")
	waitNoProcess("xray.exe", 3*time.Second)
	return !processAlive("xray.exe")
}

// processAlive — в proc_windows.go: нативный Toolhelp32 вместо tasklist,
// который может зависнуть на машинах с проблемным сетевым фильтром.

// waitNoProcess ждёт, пока taskkill действительно завершит процесс: пока
// sing-box.exe жив, Wintun-адаптер остаётся открытым и новое ядро с тем же
// именем падает с ERROR_ALREADY_EXISTS.
func waitNoProcess(name string, d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !processAlive(name) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// coresAlive — для watchdog: процесс ядра жив, даже если Clash API временно
// не ответил из-за нагрузки/скачиваний. Такой туннель не нужно перезапускать.
func coresAlive() bool {
	out, _ := runHiddenC("tasklist", "/FI", "IMAGENAME eq sing-box.exe", "/NH")
	if strings.Contains(strings.ToLower(out), "sing-box.exe") {
		return true
	}
	out, _ = runHiddenC("tasklist", "/FI", "IMAGENAME eq xray.exe", "/NH")
	return strings.Contains(strings.ToLower(out), "xray.exe")
}

// tunNameConflict — Wintun не смог создать адаптер, потому что имя занято.
// Текст ошибки приходит из Win32 на языке системы, поэтому проверяем оба
// варианта: английский и русский.
func tunNameConflict(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "already exist") ||
		strings.Contains(low, "уже существует") ||
		strings.Contains(low, "cannot create a file") ||
		strings.Contains(low, "не удается создать файл") ||
		strings.Contains(low, "не удаётся создать файл") ||
		strings.Contains(low, "configure tun interface") ||
		strings.Contains(low, "device is not ready")
}

// cleanupTunRoutes убирает маршруты, которые sing-box с auto_route оставил
// после аварийного завершения. Без этого в таблице маршрутизации остаются
// 0.0.0.0/1 и 128.0.0.0/1 через мёртвый адаптер JBVPN*: пакеты уходят в
// никуда, и получается «подключение не удалось, а интернета нет вообще» —
// ровно то, что видно в журнале как i/o timeout и DNS context deadline.
//
// Маршруты снимаем только тогда, когда живого ядра sing-box нет: пока оно
// работает, JBVPN-маршруты — часть рабочего туннеля.
func cleanupTunRoutes() {
	// Быстрый фильтр: sing-box ставит маршруты через шлюз TUN 172.19.0.2.
	// Если в таблице таких маршрутов нет (обычный случай), тяжёлый PowerShell
	// не запускаем — на слабом ПК/при множестве Wintun-устройств Get-NetRoute
	// занимает секунды. Нативный route print отрабатывает за доли секунды.
	if out, err := runHiddenCTimeout(3*time.Second, "route", "print", "-4"); err == nil &&
		!strings.Contains(out, "172.19.0.2") {
		return
	}
	ps := "$sb=@(Get-Process sing-box -ErrorAction SilentlyContinue).Count;" +
		"if ($sb -eq 0) {" +
		"  Get-NetRoute -ErrorAction SilentlyContinue |" +
		"    Where-Object { $_.InterfaceAlias -like 'JBVPN*' } |" +
		"    Remove-NetRoute -Confirm:$false -ErrorAction SilentlyContinue" +
		"}"
	_, _ = runHiddenCTimeout(15*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
}
