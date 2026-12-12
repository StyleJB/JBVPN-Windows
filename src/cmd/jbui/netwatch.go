//go:build windows

package main

import (
	"net"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Слежение за сменой сети.
//
// Раньше клиент узнавал об обрыве только по сторожу ядра: при переходе
// Wi-Fi → LTE счётчики Clash замирали, а перезапуск по «замёршим» счётчикам
// ждал 10 минут. Человек видел «подключено», но интернета не было.
//
// Теперь Windows сам сообщает об изменениях: NotifyIpInterfaceChange (адаптер
// поднялся/опустился) и NotifyUnicastIpAddressChange (сменился адрес). События
// приходят пачкой, поэтому копим их и через короткую паузу сравниваем
// «подпись» физических адаптеров. TUN-адаптер JBVPN в подпись не входит —
// иначе собственное подключение выглядело бы как смена сети и клиент
// перезапускал бы сам себя по кругу.

const afUnspec = 0 // AF_UNSPEC: и IPv4, и IPv6

var (
	iphlpapiDLL                      = windows.NewLazySystemDLL("iphlpapi.dll")
	procNotifyIPInterfaceChange      = iphlpapiDLL.NewProc("NotifyIpInterfaceChange")
	procNotifyUnicastIPAddressChange = iphlpapiDLL.NewProc("NotifyUnicastIpAddressChange")
	procCancelMibChangeNotify2       = iphlpapiDLL.NewProc("CancelMibChangeNotify2")

	// netChangeCh — «что-то изменилось». Буфер 1: серия событий схлопывается
	// в одно пробуждение, отдельная очередь не нужна.
	netChangeCh = make(chan struct{}, 1)

	// Колбэк живёт всю жизнь процесса: NewCallback держит ссылку в таблице,
	// сборщик мусора его не заберёт.
	netChangeCallback = windows.NewCallback(func(_, _, _ uintptr) uintptr {
		select {
		case netChangeCh <- struct{}{}:
		default:
		}
		return 0
	})
)

// startNetNotifications подписывается на события сети и возвращает функцию
// отписки. Если API недоступно (старая Windows), возвращается пустая функция:
// остаётся резервная проверка подписи раз в 5 секунд.
func startNetNotifications(initial bool) func() {
	var hIface, hAddr syscall.Handle
	initFlag := uintptr(0)
	if initial {
		initFlag = 1
	}

	if r, _, _ := procNotifyIPInterfaceChange.Call(
		uintptr(afUnspec), netChangeCallback, 0, initFlag,
		uintptr(unsafe.Pointer(&hIface))); r != 0 {
		hIface = 0
	}
	if r, _, _ := procNotifyUnicastIPAddressChange.Call(
		uintptr(afUnspec), netChangeCallback, 0, initFlag,
		uintptr(unsafe.Pointer(&hAddr))); r != 0 {
		hAddr = 0
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			if hIface != 0 {
				procCancelMibChangeNotify2.Call(uintptr(hIface))
			}
			if hAddr != 0 {
				procCancelMibChangeNotify2.Call(uintptr(hAddr))
			}
		})
	}
}

// networkKind — тип активной физической сети для Smart Connect.
func networkKind() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "other"
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		low := strings.ToLower(strings.TrimSpace(ifc.Name))
		if strings.Contains(low, "wi-fi") || strings.Contains(low, "wifi") ||
			strings.Contains(low, "wireless") || strings.Contains(low, "беспровод") ||
			strings.Contains(low, "wlan") {
			return "wifi"
		}
		if strings.Contains(low, "cellular") || strings.Contains(low, "mobile") ||
			strings.Contains(low, "wwan") || strings.Contains(low, "lte") ||
			strings.Contains(low, "3g") || strings.Contains(low, "4g") {
			return "cellular"
		}
		if strings.Contains(low, "ethernet") || strings.Contains(low, "локальная") {
			return "ethernet"
		}
	}
	return "other"
}

// netSignature — отпечаток физической сети: имена поднятых адаптеров и их
// глобальные адреса. Меняется при Wi-Fi → LTE, смене Wi-Fi и переподключении
// кабеля; не меняется от создания TUN, DHCP-продления того же адреса и
// служебных виртуальных адаптеров.
func netSignature() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(ifaces))
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.TrimSpace(ifc.Name)
		low := strings.ToLower(name)
		// Наш туннель и виртуальные адаптеры, которые появляются сами по себе.
		if strings.HasPrefix(low, "jbvpn") ||
			strings.Contains(low, "wi-fi direct") ||
			strings.HasPrefix(low, "local area connection*") ||
			strings.HasPrefix(low, "teredo") ||
			strings.HasPrefix(low, "isatap") {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		ips := make([]string, 0, len(addrs))
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip.String())
		}
		if len(ips) == 0 {
			continue
		}
		sort.Strings(ips)
		parts = append(parts, name+"="+strings.Join(ips, ","))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// startNetWatch запускает фоновое слежение. Останавливается вместе с окном.
func (a *App) startNetWatch() {
	stopCh := make(chan struct{})
	stopMib := startNetNotifications(false)

	a.mu.Lock()
	a.netStopCh = stopCh
	a.netSig = netSignature()
	a.mu.Unlock()

	go a.netWatchLoop(stopCh, stopMib)
}

func (a *App) stopNetWatch() {
	a.mu.Lock()
	ch := a.netStopCh
	a.netStopCh = nil
	a.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (a *App) netWatchLoop(stopCh chan struct{}, stopMib func()) {
	defer stopMib()

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-netChangeCh:
		case <-tick.C:
		}

		// Даём сети «устояться»: при переключении Wi-Fi → LTE сначала приходит
		// «адаптер опустился», через доли секунды — «поднялся другой». Без
		// паузы мы бы дёрнули транспорт дважды.
		select {
		case <-stopCh:
			return
		case <-time.After(900 * time.Millisecond):
		}

		sig := netSignature()

		a.mu.Lock()
		changed := sig != a.netSig
		a.netSig = sig
		start := changed && a.state.Connected && !a.state.Connecting && !a.netRestarting
		if start {
			a.netRestarting = true
		}
		smartWiFi, _ := a.settings["smartwifi"].(bool)
		autoConnect := changed && !a.state.Connected && !a.state.Connecting &&
			smartWiFi && a.state.HasSession && networkKind() == "wifi"
		a.mu.Unlock()

		if start {
			go a.softReconnect("сменилась сеть")
		}
		if autoConnect {
			go func() {
				if err := a.Connect(); err != nil && err != errNeedAdmin {
					a.reportErr(err)
				}
			}()
		}
	}
}

// softReconnect перезапускает только транспорт (xray.exe), не трогая sing-box
// и TUN: адаптер не пересоздаётся, маршруты не снимаются, окно не мигает.
// Если мягкий путь не удался — обычный перезапуск ядра, затем (если есть)
// транспорт по WS: на мобильных сетях Reality на нестандартном порту часто
// режется по TLS/SNI.
func (a *App) softReconnect(reason string) {
	defer func() {
		a.mu.Lock()
		a.netRestarting = false
		a.mu.Unlock()
	}()

	a.mu.Lock()
	connected := a.state.Connected
	var links []string
	if connected {
		links = a.currentLinksLocked()
	}
	a.mu.Unlock()

	if !connected {
		return
	}

	// Wi-Fi может «мигать»: интерфейс то поднимается, то падает. Если сети
	// нет, перезапуск транспорта только засоряет журнал и рвёт уже открытые
	// соединения. Ждём, пока вернётся маршрут хотя бы до одного узла.
	if !waitEndpoint(links, 12*time.Second) {
		coreLogf("сеть ещё не вернулась — транспорт не трогаю, жду интерфейс")
		return
	}

	coreLogf("сеть изменилась — мягко перезапускаю транспорт")

	if len(links) > 0 {
		if err := a.engine.retransportLinks(links, 7*time.Second); err == nil {
			coreLogf("транспорт поднят заново без пересоздания TUN (%d узлов)", len(links))
			a.mu.Lock()
			a.state.LastError = ""
			a.mu.Unlock()
			a.pushState()
			return
		} else {
			coreLogf("мягкий перезапуск не удался: %v", err)
		}
	}

	a.restartCore(reason)
}

// waitEndpoint ждёт, пока хотя бы один узел станет доступен напрямую.
// Это дешёвая проверка «интернет вернулся», не трогающая TUN.
func waitEndpoint(links []string, timeout time.Duration) bool {
	if len(links) == 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	for {
		for _, link := range links {
			if endpointReachable(link, 1500*time.Millisecond) == nil {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Second)
	}
}
