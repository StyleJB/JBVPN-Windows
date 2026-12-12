//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"jbvpn/win/internal/core"
)

// Режимы работы — то, что пользователь выбирает на главном экране.
//
// proxy — только системный прокси (HTTP 127.0.0.1:10808). Работает без прав
// администратора, но покрывает лишь те программы, что уважают настройки
// прокси Windows (браузеры, часть клиентов).
//
// tun — весь трафик системы через виртуальный адаптер. Транспорт держит Xray
// (VLESS/Reality/WS отлажен на всех узлах), перехват и правила по процессам —
// sing-box, как в 1.9.x. Нужны права администратора.
//
// mixed — и TUN, и системный прокси одновременно: программы, которые умеют
// прокси, идут напрямую в sing-box, остальные — через адаптер. Так «стреляет»
// в любом случае, поэтому режим выбран по умолчанию.
const (
	modeProxy = "proxy"
	modeTUN   = "tun"
	modeMixed = "mixed"
)

// errNeedAdmin — сигнал интерфейсу: показать UAC и перезапуститься.
var errNeedAdmin = errors.New("для этого режима нужны права администратора")

type engOpts struct {
	Mode       string
	SplitMode  string
	Exes       []string
	KillSwitch bool
	LanAccess  bool
	BypassRu   bool
	MTU        int
	DNS        string
	// Stack — стек TUN, который пользователь выбрал в настройках
	// ("system" или "gvisor"); пусто — авто (system, затем gvisor).
	Stack string
	// ProbeInterval — как часто Xray проверяет узлы авто-режима (секунды).
	// 0 — значение по умолчанию (10 с).
	ProbeInterval int
	// ProbeTimeout — запас на одну проверку узла (секунды), используется
	// клиентским сторожем и диагностикой.
	ProbeTimeout int
}

// engine держит оба ядра и умеет поднимать их в нужной комбинации.
type engine struct {
	tunRepaired bool   // адаптер уже вычищен в этом подключении
	tunName     string // имя адаптера, выбранное для этого подключения
	mu          sync.Mutex
	// startMu не даёт двум подключениям одновременно запускать/перезапускать
	// ядра. Без него failover и сторож могли spawn'ить второй xray поверх
	// первого, а затем оба ждали порт 10809.
	startMu sync.Mutex
	cmds    []*exec.Cmd
	files   []*os.File
	done    map[*exec.Cmd]chan error // завершение процесса, чтобы не ждать вслепую
	state   string                   // "", "proxy", "tun", "mixed"
	stack   string                   // стек TUN, на котором поднялись
	active  engOpts

	// Транспорт (xray.exe) для мягкого перезапуска при смене сети: процесс,
	// путь к exe и файл конфига. sing-box при этом не трогаем.
	xrayCmd *exec.Cmd
	xrayExe string
	xrayCfg string
	// xrayLinks — ссылки, из которых собран текущий транспорт. В авто-режиме
	// их несколько: при смене сети пересобираем конфиг со всеми узлами, а не
	// привязываемся к одному.
	xrayLinks []string
}

// errXrayStuck — ядро зависло так, что его не убивает даже taskkill.
// В этом состоянии бессмысленно перебирать узлы: нужен перезапуск Windows.
var errXrayStuck = errors.New("ядро xray зависло и не завершается — перезагрузите компьютер")

func newEngine() *engine { return &engine{} }

func (e *engine) connect(n *Node, link string, o engOpts) error {
	if n == nil {
		return errors.New("узел не выбран")
	}
	if link == "" {
		return errors.New("у узла нет ссылки подключения")
	}
	return e.connectLinks([]string{link}, o)
}

// connectLinks поднимает транспорт из одной или нескольких ссылок. Несколько
// ссылок — авто-режим: Xray сам проверяет узлы и переключает новые соединения
// на живой/быстрый, не пересоздавая TUN.
func (e *engine) connectLinks(links []string, o engOpts) error {
	if len(links) == 0 {
		return errors.New("у узла нет ссылки подключения")
	}
	if o.Mode == "" {
		o.Mode = modeMixed
	}
	if o.Mode != modeProxy && !isAdmin() {
		return errNeedAdmin
	}

	vs := make([]*core.VLESS, 0, len(links))
	ips := make([]string, 0, len(links))
	hosts := make([]string, 0, len(links))
	valid := make([]string, 0, len(links))
	var firstErr error
	for _, link := range links {
		v, err := core.ParseVLESS(link)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		vs = append(vs, v)
		ips = append(ips, core.ResolveHost(v.Host))
		hosts = append(hosts, v.Host)
		valid = append(valid, link)
	}
	if len(vs) == 0 {
		if firstErr != nil {
			return fmt.Errorf("не удалось разобрать ссылку узла: %w", firstErr)
		}
		return errors.New("у узла нет ссылки подключения")
	}

	sp := &core.SplitConfig{
		Enabled:    len(o.Exes) > 0,
		Mode:       o.SplitMode,
		Exes:       o.Exes,
		BlockIPv6:  true,
		KillSwitch: o.KillSwitch,
		LanAccess:  o.LanAccess,
		BypassRu:   o.BypassRu,
	}

	// Старый xray мог остаться от аварийного завершения и держать 10809.
	// Делаем это ДО e.stop()/spawn, чтобы не убить новый транспорт.
	// Если процесс не убивается (завис в сетевом фильтре/антивирусе),
	// дальше пробовать узлы бессмысленно — показываем понятную причину.
	if !killStaleXray() {
		return errXrayStuck
	}
	e.stop()
	e.tunRepaired = false
	// Системный прокси гасим до старта: если прошлый запуск упал на середине,
	// в реестре остался бы мёртвый 127.0.0.1:10808 и «нет интернета».
	_ = setSystemProxy(false, "")

	var errRun error
	switch o.Mode {
	case modeProxy:
		// Даже «лёгкий» режим собираем цепочкой: транспорт у нас Xray (он
		// проверен на всех узлах), sing-box только принимает прокси.
		errRun = e.startChain(vs, valid, ips, hosts, sp, o, true, core.ModeProxy)
	case modeTUN:
		errRun = e.startChain(vs, valid, ips, hosts, sp, o, false, core.ModeTun)
	case modeMixed:
		errRun = e.startChain(vs, valid, ips, hosts, sp, o, true, core.ModeTun)
	default:
		return fmt.Errorf("неизвестный режим %q", o.Mode)
	}
	if errRun != nil {
		e.stop()
		return errRun
	}

	e.mu.Lock()
	e.state = o.Mode
	e.active = o
	e.mu.Unlock()
	return nil
}

// startChain — Xray как транспорт + sing-box как TUN/правила (и прокси в mixed).
func (e *engine) startChain(vs []*core.VLESS, links []string, hostIPs, hostNames []string, sp *core.SplitConfig, o engOpts, systemProxy bool, sbMode string) error {
	if !e.startMu.TryLock() {
		return errors.New("подключение уже выполняется")
	}
	defer e.startMu.Unlock()
	xray := findXray()
	if xray == "" {
		return errors.New("не найдено ядро xray.exe рядом с программой — переустановите JB VPN")
	}
	var xcfg []byte
	var err error
	if len(vs) == 1 {
		xcfg, err = core.BuildXray(vs[0], core.ModeProxy, hostIPs[0])
	} else {
		xcfg, err = core.BuildXrayMulti(vs, core.ModeProxy, hostIPs, o.ProbeInterval)
	}
	if err != nil {
		return fmt.Errorf("не удалось собрать конфиг транспорта: %w", err)
	}
	xpath := filepath.Join(appDir(), "xray-ui.json")
	if err := os.WriteFile(xpath, xcfg, 0o600); err != nil {
		return err
	}
	xcmd, xoff, err := e.spawn(xray, xpath, "xray")
	if err != nil {
		return fmt.Errorf("транспорт не запустился: %v", err)
	}
	e.mu.Lock()
	e.xrayCmd, e.xrayExe, e.xrayCfg = xcmd, xray, xpath
	e.xrayLinks = append([]string(nil), links...)
	e.mu.Unlock()
	// Любая ошибка ниже не должна оставлять xray сиротой: иначе следующие
	// попытки будут стартовать поверх зависшего процесса и порт 10809
	// останется занятым мёртвым транспортом.
	xrayOK := false
	defer func() {
		if !xrayOK {
			e.killOne(xcmd)
			waitNoProcess("xray.exe", 2*time.Second)
		}
	}()
	// Ждём порт, но следим и за процессом: если Xray упал (битая ссылка,
	// занят порт), незачем ждать все 25 секунд — сразу показываем причину.
	// 25 с — запас на первый запуск после установки: антивирус может
	// сканировать xray.exe несколько секунд, и старые 10 с не хватало.
	if ok, why := e.waitReady(core.SocksPort, 25*time.Second, xcmd); !ok {
		e.killOne(xcmd)
		waitNoProcess("xray.exe", 2*time.Second)
		if processAlive("xray.exe") {
			return fmt.Errorf("%w (%s)", errXrayStuck, why)
		}
		return fmt.Errorf("транспорт не открыл локальный порт (%s). %s", why, tailSince(xoff, 20))
	}

	sb := findSingBox()
	if sb == "" {
		return errors.New("не найдено ядро sing-box.exe рядом с программой")
	}
	spath := filepath.Join(appDir(), "sb-ui.json")

	// Стеки TUN. Сначала пробуем выбранный пользователем (по умолчанию system),
	// и если ядро упало или адаптер не появился — автоматически перезапускаемся
	// на gvisor: пользовательский стек не зависит от драйверов и антивирусов,
	// которые чаще всего и ломают TUN.
	stacks := []string{"system", "gvisor"}
	switch o.Stack {
	case "gvisor":
		stacks = []string{"gvisor"}
	case "system":
		stacks = []string{"system", "gvisor"}
	}

	// Адаптер от прошлой сессии Wintun не переиспользует: он открывает его как
	// чужое устройство и может залипнуть на десятки секунд, а если от адаптера
	// остался «призрак» в PnP — падает с ERROR_ALREADY_EXISTS. Поэтому сначала
	// добиваем ядра прошлой сессии, потом убираем адаптер, а если имя всё равно
	// занято — берём следующее.
	if sbMode != core.ModeProxy && !e.tunRepaired {
		// Один раз на подключение: если первый узел не подошёл, второй не
		// должен снова тратить до 10 секунд на ту же уборку.
		killStaleCores()
		// Маршруты прошлой аварийной сессии снимаем до создания адаптера:
		// иначе direct-соединение самого ядра уходит в мёртвый TUN и падает
		// по таймауту (в журнале — i/o timeout к живому узлу и DNS deadline).
		cleanupTunRoutes()
		// Старые JBVPN* не удаляем синхронно: это десятки секунд PowerShell/PnP
		// и именно из-за этого подключение занимало ~40 с. Новое уникальное имя
		// не конфликтует с остатками; уборку старых делаем в фоне после
		// отключения (см. Disconnect).
		name := freshTunName()
		core.SetTunInterfaceName(name)
		e.mu.Lock()
		e.tunName = name
		e.mu.Unlock()
		if name != tunIfaceName {
			e.note("TUN: адаптер " + tunIfaceName + " остался в системе и не удалился — работаю через " + name)
		}
		e.tunRepaired = true
	}

	var why string
	done := false
	for _, stack := range stacks {
		iface := core.TunInterfaceName()
		for try := 0; ; try++ {
			cfg, err := core.BuildSingBoxChainedStackMulti(sbMode, sp, stack, hostIPs, hostNames)
			if err != nil {
				return fmt.Errorf("не удалось собрать конфиг туннеля: %w", err)
			}
			if cfg, err = core.PatchConfig(cfg, o.MTU, o.DNS); err != nil {
				return err
			}
			if err := os.WriteFile(spath, cfg, 0o600); err != nil {
				return err
			}
			scmd, soff, err := e.spawn(sb, spath, "sing-box/"+stack)
			if err != nil {
				why = err.Error()
				break
			}
			ok, w := e.waitReadyTun(core.SBMixedPort, scmd, soff)
			if !ok {
				e.killOne(scmd)
				tail := tailSince(soff, 20)
				why = w + ". " + tail
				e.note("стек " + stack + " не поднялся: " + w)
				// Даже без «already exists» Wintun может зависнуть на старом
				// имени: адаптера уже не видно в PnP, а драйвер всё ещё держит
				// его внутри. В этом случае помогает только новое имя.
				if sbMode != core.ModeProxy && try < 2 && !tunNameConflict(tail) {
					if msg := repairTunAdapter(iface); msg != "" {
						e.note("TUN: " + iface + ": " + msg)
					}
					n := freshTunName()
					if n == "" || n == iface {
						n = nextTunName(iface)
					}
					if n != "" {
						e.note("TUN: " + iface + " не открылся за отведённое время — пробую " + n)
						core.SetTunInterfaceName(n)
						e.mu.Lock()
						e.tunName = n
						e.mu.Unlock()
						_ = repairTunAdapter(n)
						iface = n
						continue
					}
				}
				// Wintun: «Cannot create a file when that file already exists» —
				// имя адаптера занято остатком прошлой сессии. Это лечится не
				// ожиданием, а другим именем: перезапускаем стек сразу.
				if tunNameConflict(tail) && try < 5 {
					// Не переиспользуем то же имя: после kill sing-box handle
					// Wintun может ещё секунду держать драйвер, а netsh/PnP уже
					// не показывают адаптер. Всегда берём новое уникальное имя —
					// это быстрее, чем ждать освобождения «призрака».
					if msg := repairTunAdapter(iface); msg != "" {
						e.note("TUN: " + iface + ": " + msg)
					}
					n := freshTunName()
					if n == "" || n == iface {
						n = nextTunName(iface)
					}
					if n != "" {
						e.note("TUN: " + iface + " занят — пробую " + n)
						core.SetTunInterfaceName(n)
						e.mu.Lock()
						e.tunName = n
						e.mu.Unlock()
						_ = repairTunAdapter(n)
						iface = n
						continue
					}
				}
				break
			}
			// В TUN и Mixed ядро обязано создать адаптер — порт сам по себе
			// ничего не доказывает (сокет может слушать и без wintun).
			if sbMode != core.ModeProxy && !waitIface(iface, 6*time.Second) {
				e.killOne(scmd)
				why = "адаптер " + iface + " не появился. " + tailSince(soff, 20)
				e.note("стек " + stack + ": адаптер " + iface + " не появился")
				break
			}
			// Clash API 19090 открывается чуть позже mixed-порта; проверка
			// трафика сначала идёт через SOCKS Xray (см. probeTunnelNode),
			// поэтому здесь не блокируем подключение ожиданием API.
			e.mu.Lock()
			e.stack = stack
			e.mu.Unlock()
			why = ""
			done = true
			break
		}
		if done {
			break
		}
	}
	if why != "" {
		if tunNameConflict(why) {
			why += " (адаптер с таким именем остался в системе и не удаляется —" +
				" перезагрузите компьютер или удалите устройство JBVPN в диспетчере устройств)"
		}
		return fmt.Errorf("туннель не поднялся: %s", clip(why, 700))
	}

	if systemProxy {
		if err := setSystemProxy(true, fmt.Sprintf("127.0.0.1:%d", core.SBMixedPort)); err != nil {
			// В Mixed TUN уже поднят и покрывает трафик. Ошибка записи
			// системного прокси не должна ронять рабочий туннель.
			if sbMode == core.ModeProxy {
				return fmt.Errorf("не удалось включить системный прокси: %v", err)
			}
			e.note("системный прокси не включился (TUN работает): " + err.Error())
		}
	} else {
		_ = setSystemProxy(false, "")
	}
	xrayOK = true
	return nil
}

// retransport перезапускает только xray.exe с (возможно) другой ссылкой,
// оставляя sing-box и TUN-адаптер как есть. Это «мягкое» переподключение
// после смены сети: новый сокет до узла поднимается за секунду, маршруты и
// системный прокси не пересоздаются.
func (e *engine) retransport(link string, wait time.Duration) error {
	return e.retransportLinks([]string{link}, wait)
}

// retransportLinks — то же, но для авто-режима: конфиг пересобирается со
// всеми узлами, чтобы после смены Wi-Fi снова работал и failover.
func (e *engine) retransportLinks(links []string, wait time.Duration) error {
	e.mu.Lock()
	exe, cfg, old := e.xrayExe, e.xrayCfg, e.xrayCmd
	probeInterval := e.active.ProbeInterval
	e.mu.Unlock()
	if exe == "" || cfg == "" {
		return errors.New("транспорт не запущен")
	}
	// После установки/обновления антивирус может задерживать старт ядра.
	// Не обрываем ожидание раньше 15 с, иначе TUN останется без транспорта.
	if wait < 15*time.Second {
		wait = 15 * time.Second
	}

	vs := make([]*core.VLESS, 0, len(links))
	ips := make([]string, 0, len(links))
	valid := make([]string, 0, len(links))
	for _, link := range links {
		v, err := core.ParseVLESS(link)
		if err != nil {
			continue
		}
		vs = append(vs, v)
		ips = append(ips, core.ResolveHost(v.Host))
		valid = append(valid, link)
	}
	if len(vs) == 0 {
		return errors.New("нет валидных ссылок для транспорта")
	}
	var xcfg []byte
	var err error
	if len(vs) == 1 {
		xcfg, err = core.BuildXray(vs[0], core.ModeProxy, ips[0])
	} else {
		xcfg, err = core.BuildXrayMulti(vs, core.ModeProxy, ips, probeInterval)
	}
	if err != nil {
		return fmt.Errorf("не удалось собрать конфиг транспорта: %w", err)
	}
	if err := os.WriteFile(cfg, xcfg, 0o600); err != nil {
		return err
	}

	if old != nil {
		e.killOne(old)
	}
	xcmd, xoff, err := e.spawn(exe, cfg, "xray")
	if err != nil {
		return fmt.Errorf("транспорт не запустился: %v", err)
	}
	if ok, why := e.waitReady(core.SocksPort, wait, xcmd); !ok {
		e.killOne(xcmd)
		return fmt.Errorf("транспорт не открыл локальный порт (%s). %s", why, tailSince(xoff, 12))
	}

	e.mu.Lock()
	e.xrayCmd = xcmd
	e.xrayLinks = append([]string(nil), valid...)
	e.mu.Unlock()
	return nil
}

// spawn запускает ядро, отдаёт процесс и смещение в логе: по нему видно,
// что именно ядро написало за текущий запуск.
func (e *engine) spawn(exe, cfgPath, tag string) (*exec.Cmd, int64, error) {
	var off int64
	f, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		f = nil
	} else {
		if st, err := f.Stat(); err == nil {
			off = st.Size()
		}
		fmt.Fprintf(f, "\n==== %s старт %s (%s) ====\n", tag, time.Now().Format("2006-01-02 15:04:05"), filepath.Base(exe))
	}
	cmd := exec.Command(exe, "run", "-c", cfgPath)
	cmd.Dir = exeDir()
	cmd.SysProcAttr = hideWindow()
	if f != nil {
		cmd.Stdout = f
		cmd.Stderr = f
	}
	if err := cmd.Start(); err != nil {
		if f != nil {
			f.Close()
		}
		return nil, off, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	e.mu.Lock()
	e.cmds = append(e.cmds, cmd)
	if f != nil {
		e.files = append(e.files, f)
	}
	if e.done == nil {
		e.done = map[*exec.Cmd]chan error{}
	}
	e.done[cmd] = done
	e.mu.Unlock()
	return cmd, off, nil
}

// waitReady ждёт открытия порта, но прекращает ожидание сразу, если процесс
// ядра уже завершился.
func (e *engine) waitReady(port int, d time.Duration, cmd *exec.Cmd) (bool, string) {
	deadline := time.Now().Add(d)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
			c.Close()
			return true, ""
		}
		e.mu.Lock()
		ch := e.done[cmd]
		e.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
				return false, "ядро завершилось сразу после старта"
			default:
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false, fmt.Sprintf("за %d с порт %d не открылся", int(d/time.Second), port)
}

// waitReadyTun ждёт локальный порт sing-box, но с запасом по времени: первое
// открытие Wintun-адаптера на части систем идёт десятки секунд, и sing-box
// пишет "open interface take too much time to finish!". Раньше ожидание
// обрывалось на 15-й секунде, и подключение падало, хотя TUN вот-вот встал.
func (e *engine) waitReadyTun(port int, cmd *exec.Cmd, logOff int64) (bool, string) {
	const soft = 10 * time.Second // обычный старт
	const hard = 18 * time.Second // залипший Wintun: быстрее уходим на новое имя
	start := time.Now()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	slow := false
	for {
		if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
			c.Close()
			return true, ""
		}
		e.mu.Lock()
		ch := e.done[cmd]
		e.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
				return false, "ядро завершилось сразу после старта"
			default:
			}
		}
		el := time.Since(start)
		if el > soft && !slow {
			l := strings.ToLower(tailSince(logOff, 8))
			if strings.Contains(l, "take too much time") || strings.Contains(l, "open interface") {
				slow = true
				e.note("TUN открывается медленно — ждём до 25 с")
			}
		}
		if slow && el > hard {
			return false, "адаптер TUN открывался дольше 25 с — Windows не может создать виртуальный адаптер"
		}
		if !slow && el > soft+10*time.Second {
			return false, fmt.Sprintf("за %d с порт %d не открылся", int(el/time.Second), port)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// killOne гасит только этот процесс (нужно при переборе стеков TUN).
func (e *engine) killOne(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	e.mu.Lock()
	ch := e.done[cmd]
	delete(e.done, cmd)
	for i, c := range e.cmds {
		if c == cmd {
			e.cmds = append(e.cmds[:i], e.cmds[i+1:]...)
			break
		}
	}
	e.mu.Unlock()
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if ch != nil {
		select {
		case <-ch:
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// stop гасит оба ядра и снимает системный прокси. Вызывается и при отключении,
// и при закрытии программы: иначе браузер остался бы с мёртвым прокси.
func (e *engine) stop() {
	e.mu.Lock()
	cmds, files, done := e.cmds, e.files, e.done
	e.cmds, e.files, e.done = nil, nil, nil
	e.state = ""
	e.stack = ""
	e.xrayCmd, e.xrayExe, e.xrayCfg = nil, "", ""
	e.mu.Unlock()

	for _, cmd := range cmds {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	for cmd, ch := range done {
		_ = cmd
		select {
		case <-ch:
		case <-time.After(1 * time.Second):
		}
	}
	for _, f := range files {
		_ = f.Close()
	}
	_ = setSystemProxy(false, "")
	// Маршруты/адаптеры чистим не здесь: e.stop() вызывается и в failover,
	// где PowerShell-очистка добавляла 20+ секунд. Это делает startChain
	// (один раз на подключение) и Disconnect в фоне.
}

// note пишет в журнал строку клиента (видно рядом с выводом ядер).
func (e *engine) note(msg string) {
	if f, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		fmt.Fprintf(f, "[%s] клиент: %s\n", time.Now().Format("15:04:05"), msg)
		f.Close()
	}
}

// tailSince — последние строки лога, появившиеся после смещения off.
func tailSince(off int64, lines int) string {
	raw, err := os.ReadFile(logPath())
	if err != nil || len(raw) == 0 {
		return "журнал пуст"
	}
	if off > 0 && off < int64(len(raw)) {
		raw = raw[off:]
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return clip(strings.Join(parts, " "), 700)
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// waitIface ждёт появления сетевого адаптера с таким именем.
func waitIface(name string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ifaceExists(name) {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

func ifaceExists(name string) bool {
	cmd := exec.Command("netsh", "interface", "show", "interface", "name="+name)
	cmd.SysProcAttr = hideWindow()
	out, err := cmd.Output()
	return err == nil && bytes.Contains(out, []byte(name))
}

// tunIface — имя адаптера, выбранное для текущего подключения.
func (e *engine) tunIface() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tunName
}

func (e *engine) mode() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

func waitPort(port int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			c.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func logPath() string { return filepath.Join(appDir(), "sb-ui.log") }

// refreshPings оставлен для совместимости: интерфейс получает свежие цифры
// событием "nodes" после каждой проверки.
func (a *App) refreshPings() {
	nodes, _ := a.PingAll()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "nodes", nodes)
	}
}

// coreSelfTest — дымовая проверка ядра без сети: разбор ссылки + сборка
// конфигов всех трёх режимов (ловит разъехавшиеся поля JSON ещё до запуска).
func coreSelfTest() map[string]any {
	const link = "vless://11111111-2222-3333-4444-555555555555@example.com:443?encryption=none&security=tls&sni=example.com&type=ws&path=%2Fws#test"
	v, err := core.ParseVLESS(link)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := map[string]any{}
	cfgProxy, err := core.BuildSingBox(v, core.ModeProxy, "127.0.0.1", &core.SplitConfig{})
	if err != nil {
		return map[string]any{"ok": false, "error": "proxy: " + err.Error()}
	}
	out["proxyBytes"] = len(cfgProxy)

	patched, err := core.PatchConfig(cfgProxy, 1400, "google")
	if err != nil {
		return map[string]any{"ok": false, "error": "patch: " + err.Error()}
	}
	out["patchedBytes"] = len(patched)

	chain, err := core.BuildSingBoxChained(core.ModeTun, &core.SplitConfig{Enabled: true, Mode: "include", Exes: []string{`C:\x\app.exe`}})
	if err != nil {
		return map[string]any{"ok": false, "error": "chain: " + err.Error()}
	}
	out["chainBytes"] = len(chain)

	xcfg, err := core.BuildXray(v, core.ModeProxy, "127.0.0.1")
	if err != nil {
		return map[string]any{"ok": false, "error": "xray: " + err.Error()}
	}
	out["xrayBytes"] = len(xcfg)
	out["ok"] = true
	out["mode"] = core.ModeProxy
	out["admin"] = isAdmin()
	out["xray"] = findXray()
	return out
}
