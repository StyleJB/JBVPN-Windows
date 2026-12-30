//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"jbvpn/win/internal/core"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const appVersion = "1.11.36"

// appBuild — дата сборки для окна «О программе» (одна строка, чтобы
// обновлять её вместе с версией, а не искать по разметке).
const appBuild = "30.12.2026"

// autoNodeID — псевдо-узел «Авто»: клиент собирает транспорт сразу со всеми
// локациями, а Xray выбирает быстрейшую и переключается при сбое.
const autoNodeID = "__auto"

// nodePing — задержка для сортировки/выбора: локальный TCP-замер, если он уже
// есть, иначе серверный latency_ms (до завершения локального замера).
func nodePing(n Node) int {
	if n.Ping > 0 {
		return n.Ping
	}
	if n.SrvPing > 0 {
		return n.SrvPing
	}
	return 0
}

// State — то, что рисует главный экран.
type State struct {
	Connected     bool   `json:"connected"`
	Connecting    bool   `json:"connecting"`
	Disconnecting bool   `json:"disconnecting"`
	NodeID        string `json:"nodeId"`
	NodeName      string `json:"nodeName"`
	Country       string `json:"country"`
	Flag          string `json:"flag"`
	Protocol      string `json:"protocol"`
	Ping          int    `json:"ping"`
	Upload        int64  `json:"upload"`
	Download      int64  `json:"download"`
	UpSpeed       int64  `json:"upSpeed"`
	DownSpeed     int64  `json:"downSpeed"`
	SessionStart  int64  `json:"sessionStart"`
	Mode          string `json:"mode"`
	Version       string `json:"version"`
	Email         string `json:"email"`
	Plan          string `json:"plan"`
	Expires       string `json:"expires"`
	HasSession    bool   `json:"hasSession"`
	HasKey        bool   `json:"hasKey"`
	LastError     string `json:"lastError,omitempty"`
}

// Node — узел в списке.
type Node struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Country  string `json:"country"`
	Flag     string `json:"flag"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Ping     int    `json:"ping"`
	Load     int    `json:"load"`
	Online   bool   `json:"online"`
	Primary  bool   `json:"primary"`
	// Серверные метрики узла: задержка/потери с billing и флаг деградации.
	// Ping выше — локальный TCP-замер; если он ещё не сделан/не прошёл,
	// для сортировки и авто-выбора используется SrvPing.
	SrvPing  int     `json:"srvPing,omitempty"`
	LossPct  float64 `json:"lossPct,omitempty"`
	Degraded bool    `json:"degraded,omitempty"`

	// exitIP — настоящий публичный адрес узла из кабинета (поле exit_ip).
	// По нему проверяем, что трафик вышел именно через выбранный узел, а не
	// через запасной. Домен резолвить нельзя: под TUN DNS идёт через туннель
	// и может вернуть не тот адрес — проверка ругалась на рабочем туннеле.
	exitIP string
}

// AppItem — приложение для раздельного туннеля.
type AppItem struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Publisher string `json:"publisher"`
	Procs     int    `json:"procs"`
	Running   bool   `json:"running"`
	Selected  bool   `json:"selected"`
}

type App struct {
	ctx context.Context

	mu       sync.Mutex
	state    State
	nodes    []Node
	links    map[string]string
	linksWS  map[string]string
	apps     []AppItem
	settings map[string]any
	session  *Session
	engine   *engine

	trafficStop chan struct{}
	trafficGen  int
	restarts    []time.Time // перезапуски ядра сторожем (окно restartWindow)
	// stopSeq растёт при каждом ручном отключении. Асинхронный сторож и
	// отложенные переподключения запоминают номер и не поднимают туннель,
	// если пользователь успел нажать «Отключить».
	stopSeq int

	netStopCh     chan struct{} // закрывается при выходе: останавливает слежение за сетью
	netSig        string        // подпись физической сети на прошлом шаге
	netRestarting bool          // уже переподключаемся из-за смены сети

	// Учёт сессии «1 ключ = 1 приложение»: heartbeat и текущий UUID ключа.
	sessionCancel context.CancelFunc
	sessionUUID   string

	deviceCode string

	forceConnect bool
	forceQuit    bool
}

func NewApp() *App {
	sess := LoadSession()
	// Токен читаем сразу, до сетевого reload(). Иначе фронтенд успевает
	// получить HasSession=false и открывает окно входа поверх живой сессии.
	hasSession := sess != nil && strings.TrimSpace(sess.Token) != ""
	email := ""
	if sess != nil {
		email = sess.Email
	}
	a := &App{
		state: State{
			Version:    appVersion,
			Protocol:   "—",
			Mode:       modeMixed,
			HasSession: hasSession,
			Email:      email,
		},
		settings: loadSettings(),
		session:  sess,
		engine:   newEngine(),
		links:    map[string]string{},
		linksWS:  map[string]string{},
	}
	return a
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	rotateLogIfNeeded()
	// Прошлый запуск мог завершиться аварийно в Mixed/Прокси: тогда в реестре
	// остаётся ProxyEnable=1 на мёртвый 127.0.0.1:10819/10808, и браузеры
	// показывают «нет интернета» ещё до подключения. Снимаем только свой прокси.
	clearOwnStaleSystemProxy()
	// Сессия могла появиться после старта (логин в старом клиенте) — читаем
	// её ещё раз и подтягиваем конфигурацию с сервера в фоне.
	a.session = LoadSession()
	if a.session != nil && strings.TrimSpace(a.session.Token) != "" {
		a.mu.Lock()
		a.state.HasSession = true
		if a.session.Email != "" {
			a.state.Email = a.session.Email
		}
		a.mu.Unlock()
	}
	a.startTray()
	a.startNetWatch()
	// Автозапуск: настройка по умолчанию true, но HKCU\Run раньше никто не
	// создавал. Проверяем задачу планировщика и создаём при необходимости.
	if on, _ := a.settings["autostart"].(bool); on && !autostartEnabled() {
		if err := setAutostart(true); err != nil {
			a.engine.note(fmt.Sprintf("Автозапуск не включён: %v", err))
		}
	}
	go a.smartScheduleLoop()
	go a.configRefreshLoop()
	go func() {
		_ = a.reload()
		a.pushState()
		// Скан приложений и проверка обновлений не должны задерживать
		// подключение: на слабом ПК/при медленной сети они отнимали десятки
		// секунд до старта xray. Запускаем их параллельно в фоне.
		go func() {
			_ = a.GetApps()
			a.pushState()
		}()
		go a.autoUpdateCheck()
		// «Подключаться автоматически»: соединение поднимаем уже после того,
		// как окно отрисовалось, — иначе первый кадр ждал бы 12 секунд.
		on, _ := a.settings["autoconnect"].(bool)
		if (on || a.forceConnect) && a.state.HasSession && len(a.nodes) > 0 {
			if err := a.Connect(); err != nil {
				if err == errNeedAdmin {
					a.engine.note("Автоподключение: нужны права администратора — запустите клиент от имени администратора")
				} else {
					a.reportErr(err)
				}
			}
		}
	}()
}

// smartScheduleLoop — «Автоподключение по расписанию». Проверяем раз в 30
// секунд; если сейчас рабочее окно и VPN выключен — поднимаем туннель.
// Обратное отключение по расписанию не делаем: нельзя обрывать пользователя,
// который сам включил VPN вне окна.
func (a *App) smartScheduleLoop() {
	if a.ctx == nil {
		return
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
			a.mu.Lock()
			enabled, _ := a.settings["schedule"].(bool)
			startS, _ := a.settings["scheduleStart"].(string)
			endS, _ := a.settings["scheduleEnd"].(string)
			connected, connecting, hasSession := a.state.Connected, a.state.Connecting, a.state.HasSession
			a.mu.Unlock()
			if !enabled || connected || connecting || !hasSession || !withinSchedule(startS, endS) {
				continue
			}
			if err := a.Connect(); err != nil {
				if err == errNeedAdmin {
					a.engine.note("Автоподключение: нужны права администратора — запустите клиент от имени администратора")
				} else {
					a.reportErr(err)
				}
			}
		}
	}
}

// configRefreshLoop подтягивает /config раз в 5 минут, чтобы статусы здоровья
// узлов (online/degraded/latency_ms/loss_pct) обновлялись без перезапуска
// клиента. Активный туннель не пересоздаём: Xray observatory сам обходит сбои,
// а новый набор ссылок применится при следующем подключении/смене сети.
func (a *App) configRefreshLoop() {
	if a.ctx == nil {
		return
	}
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
			a.mu.Lock()
			hasSession := a.state.HasSession
			connecting := a.state.Connecting
			a.mu.Unlock()
			if !hasSession || connecting {
				continue
			}
			if err := a.reload(); err != nil {
				a.engine.note(fmt.Sprintf("обновление /config: %v", err))
				continue
			}
			a.pushState()
		}
	}
}

func withinSchedule(startS, endS string) bool {
	parse := func(v string) (int, bool) {
		parts := strings.Split(strings.TrimSpace(v), ":")
		if len(parts) != 2 {
			return 0, false
		}
		h, e1 := strconv.Atoi(parts[0])
		m, e2 := strconv.Atoi(parts[1])
		if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return 0, false
		}
		return h*60 + m, true
	}
	start, ok1 := parse(startS)
	end, ok2 := parse(endS)
	if !ok1 || !ok2 || start == end {
		return false
	}
	now := time.Now()
	cur := now.Hour()*60 + now.Minute()
	if start < end {
		return cur >= start && cur < end
	}
	return cur >= start || cur < end // окно через полночь
}

func (a *App) shutdown(ctx context.Context) {
	a.stopNetWatch()
	a.stopSession()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.engine != nil {
		a.engine.stop()
	}
}

// beforeClose: если включено «Сворачивать в трей», крестик прячет окно, а
// туннель продолжает работать (выход — через меню значка). Иначе гасим ядро и
// снимаем системный прокси, чтобы браузер не остался без интернета.
func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.Lock()
	hide := false
	if v, ok := a.settings["tray"].(bool); ok {
		hide = v
	}
	if a.forceQuit {
		hide = false
	}
	a.mu.Unlock()
	if hide {
		runtime.WindowHide(ctx)
		return true
	}
	a.shutdown(ctx)
	return false
}

// emitNodes отдаёт обновлённый список узлов в интерфейс (после замера пинга).
func (a *App) emitNodes(list []Node) {
	if a.ctx == nil {
		return
	}
	runtime.EventsEmit(a.ctx, "nodes", list)
}

func (a *App) pushState() {
	a.mu.Lock()
	st := a.state
	a.mu.Unlock()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "state", st)
	}
}

// reload тянет /config по сохранённой сессии и обновляет список узлов.
func (a *App) reload() error {
	s := LoadSession()
	a.mu.Lock()
	a.session = s
	a.mu.Unlock()

	if s == nil || s.Token == "" {
		// Аккаунта нет — пробуем ключ доступа (ссылка vless://, вставленная
		// вручную или выданная кабинетом). Так приложением можно пользоваться
		// без логина.
		if link := LoadKeyLink(); link != "" {
			if v, perr := core.ParseVLESS(link); perr == nil {
				n := Node{ID: "key", Name: keyName(v), Host: v.Host, Port: v.Port,
					Protocol: "Ключ доступа", Online: true, Primary: true}
				n.Country, n.Flag = countryOf(n.Name)
				a.mu.Lock()
				a.nodes = []Node{n}
				a.links = map[string]string{"key": link}
				a.linksWS = map[string]string{}
				a.state.HasSession = false
				a.state.HasKey = true
				a.state.Email = ""
				a.state.Plan = "Ключ доступа"
				a.state.Expires = ""
				a.state.NodeID = "key"
				a.state.NodeName = n.Name
				a.state.Country = n.Country
				a.state.Flag = n.Flag
				a.state.Protocol = n.Protocol
				a.mu.Unlock()
				go a.refreshPings()
				return nil
			}
		}
		a.mu.Lock()
		a.nodes = nil
		a.state.HasSession = false
		a.state.HasKey = false
		a.state.NodeName = ""
		a.state.NodeID = ""
		a.state.Plan = ""
		a.state.Expires = ""
		a.mu.Unlock()
		return nil
	}

	api := NewAPI().WithToken(s.Token)
	if env, derr := api.DeviceAuto(); derr != nil {
		var ae *apiError
		if errors.As(derr, &ae) && ae.Code == "devices_limit_reached" {
			a.mu.Lock()
			a.state.HasSession = true
			a.state.HasKey = false
			a.state.LastError = "Нет свободного слота для устройства. Отвяжите любое устройство в личном кабинете → «Устройства» и подключитесь снова."
			a.mu.Unlock()
			a.pushState()
			return nil
		}
		// Сеть/сервер могли не ответить: /config ниже даст более точную ошибку.
	} else {
		var code string
		decodeInto(env, "code", &code)
		a.mu.Lock()
		a.deviceCode = code
		a.mu.Unlock()
	}
	cfg, err := api.Config()
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Code == "unauthorized" || ae.Code == "session_expired") {
			// Токен устарел: показываем экран входа, но токен не стираем —
			// человек может обновить подписку и продолжить без нового пароля.
			a.mu.Lock()
			a.state.HasSession = false
			a.state.LastError = "Сессия истекла — войдите заново"
			a.mu.Unlock()
			a.pushState()
			return nil
		}
		return err
	}

	// Локальный пинг сохраняем между перезагрузками /config (раз в 5 минут
	// health-опрос не должен сбрасывать цифры в списке до следующего замера).
	type prevPing struct {
		ping int
		host string
		port int
	}
	oldPings := map[string]prevPing{}
	a.mu.Lock()
	for _, n := range a.nodes {
		oldPings[n.ID] = prevPing{ping: n.Ping, host: n.Host, port: n.Port}
	}
	a.mu.Unlock()

	nodes := make([]Node, 0, len(cfg.Servers))
	links := make(map[string]string, len(cfg.Servers))
	ws := make(map[string]string, len(cfg.Servers))
	for _, srv := range cfg.Servers {
		if !srv.Enabled {
			continue
		}
		// Встроенный L2TP/IPsec-узел (id "builtin", «Франкфурт») — не наш туннель:
		// его поднимает системный VPN Windows, а клиент умеет только VLESS/Reality
		// своим ядром. В списке он выглядел как второй «Франкфурт», а выбор его
		// заканчивался ошибкой «сервер не вернул узлы». Скрываем.
		if srv.Kind == "builtin" || srv.Protocol == "l2tp-ipsec" {
			continue
		}
		n := Node{
			ID: srv.ID, Name: srv.Name, Host: srv.Host, Port: srv.Port,
			Protocol: srv.Protocol, Load: srv.Clients, Online: srv.Online, Primary: srv.Primary,
			SrvPing: srv.LatencyMS, LossPct: srv.LossPct, Degraded: srv.Degraded,
			exitIP: srv.ExitIP,
		}
		if prev, ok := oldPings[srv.ID]; ok && prev.host == srv.Host && prev.port == srv.Port {
			n.Ping = prev.ping
		}
		// У узла может быть два варианта транспорта; какой включить, решает
		// настройка «Протокол» (auto — Reality, если он есть).
		if srv.Vless != nil {
			n.Protocol = "Reality · VLESS"
			links[srv.ID] = *srv.Vless
		}
		if srv.VlessWS != nil {
			if n.Protocol == "" {
				n.Protocol = "VLESS · WS"
			}
			ws[srv.ID] = *srv.VlessWS
			if srv.Vless == nil {
				links[srv.ID] = *srv.VlessWS
			}
		}
		n.Country, n.Flag = countryOf(srv.Name)
		nodes = append(nodes, n)
	}

	a.mu.Lock()
	a.nodes = nodes
	a.links = links
	a.linksWS = ws
	if cfg.Account != nil {
		a.state.Email = cfg.Account.Email
	}
	a.state.HasSession = true
	a.state.HasKey = false
	if cfg.Subscription != nil {
		if cfg.Subscription.Active() {
			a.state.Plan = "Premium"
		} else {
			a.state.Plan = "Не активна"
		}
		a.state.Expires = fmtDate(cfg.Subscription.ExpiresAt)
	}
	saved := str(a.settings["node"])
	if saved == "" {
		saved = s.Node
	}
	autoOn, _ := a.settings["autoServer"].(bool)
	switch {
	case saved == autoNodeID && autoOn:
		a.state.NodeID = autoNodeID
	case saved != "" && hasNode(nodes, saved):
		// Явный выбор узла: авто-режим выключаем, пока пользователь снова
		// не нажмёт карточку «Авто».
		a.state.NodeID = saved
		a.settings["autoServer"] = false
	case len(nodes) > 0 && autoOn:
		a.state.NodeID = autoNodeID
	case len(nodes) > 0:
		a.state.NodeID = nodes[0].ID
	}
	// Сохранённый узел мог исчезнуть из списка (удалён/скрыт): не оставляем
	// выбор на несуществующем id, иначе «Подключить» падает с ошибкой.
	if a.state.NodeID != autoNodeID && len(nodes) > 0 && !hasNode(nodes, a.state.NodeID) {
		a.state.NodeID = nodes[0].ID
	}
	// Заполняем карточку выбранного узла и при выключенном VPN: раньше при
	// старте здесь оставался только NodeID, а герой писал «Узел не выбран».
	if a.state.NodeID == autoNodeID {
		a.setAutoDisplayLocked()
	} else {
		for _, n := range nodes {
			if n.ID == a.state.NodeID {
				a.state.NodeName = n.Name
				a.state.Country = n.Country
				a.state.Flag = n.Flag
				a.state.Protocol = n.Protocol
				a.state.Ping = nodePing(n)
				break
			}
		}
	}
	a.mu.Unlock()

	go a.refreshPings()
	return nil
}

func hasNode(nodes []Node, id string) bool {
	for _, n := range nodes {
		if n.ID == id {
			return true
		}
	}
	return false
}

// ---------- bindings ----------

func (a *App) GetState() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

func (a *App) GetNodes() []Node {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Node, len(a.nodes))
	copy(out, a.nodes)
	return out
}

func (a *App) GetApps() []AppItem {
	// Выбор берём из настроек, а не из кэша a.apps: так галочки переживают
	// перезапуск клиента и не теряются, если экран ещё не открывался.
	a.mu.Lock()
	_, sel := a.splitAppsLocked()
	a.mu.Unlock()

	items := scanApps()
	for i := range items {
		items[i].Selected = sel[appKey(items[i].Path)]
	}
	a.mu.Lock()
	a.apps = items
	a.mu.Unlock()
	return items
}

func (a *App) GetDevices() (*DevicesInfo, error) {
	a.mu.Lock()
	s := a.session
	cur := a.deviceCode
	a.mu.Unlock()
	if s == nil || strings.TrimSpace(s.Token) == "" {
		return &DevicesInfo{}, nil
	}
	info, err := NewAPI().WithToken(s.Token).Devices()
	if err != nil {
		return nil, err
	}
	for i := range info.Devices {
		info.Devices[i].Current = cur != "" && info.Devices[i].Code == cur
	}
	return info, nil
}

func (a *App) EvictDevice(code string) error {
	a.mu.Lock()
	s := a.session
	a.mu.Unlock()
	if s == nil || strings.TrimSpace(s.Token) == "" {
		return errors.New("нужен вход в аккаунт")
	}
	return NewAPI().WithToken(s.Token).EvictDevice(code)
}

func (a *App) SelectNode(id string) error {
	a.mu.Lock()
	wasConnected := a.state.Connected
	a.state.NodeID = id
	auto := id == autoNodeID
	a.settings["autoServer"] = auto
	a.settings["node"] = id
	if auto {
		a.setAutoDisplayLocked()
	} else {
		for _, n := range a.nodes {
			if n.ID == id {
				a.state.NodeName = n.Name
				a.state.Country = n.Country
				a.state.Flag = n.Flag
				a.state.Ping = nodePing(n)
				a.state.Protocol = n.Protocol
				break
			}
		}
	}
	a.mu.Unlock()
	a.saveSplitNode(id)
	a.pushState()
	if wasConnected {
		if err := a.Disconnect(); err != nil {
			return err
		}
		return a.Connect()
	}
	return nil
}

func (a *App) Connect() error { return a.connectGuarded(-1) }

// connectGuarded — то же подключение, но с номером stopSeq. Сторож ядра
// передаёт сюда номер, снятый до асинхронной паузы: если за это время человек
// нажал «Отключить», подключение не начнётся. -1 — обычный ручной вызов.
func (a *App) connectGuarded(guard int) error {
	a.mu.Lock()
	if guard >= 0 && guard != a.stopSeq {
		a.mu.Unlock()
		return nil
	}
	if a.state.Disconnecting {
		a.mu.Unlock()
		return nil
	}
	if a.state.Connected {
		a.mu.Unlock()
		return nil
	}
	seq := a.stopSeq
	auto := a.autoModeLocked()
	node := a.currentNodeLocked()
	var autoLinks []string
	if auto {
		autoLinks = a.autoLinksLocked()
	}
	noNode := node == nil || a.pickLinkLocked(node.ID) == ""
	if (auto && len(autoLinks) == 0) || (!auto && noNode) {
		last := strings.TrimSpace(a.state.LastError)
		hasSession := a.state.HasSession
		a.mu.Unlock()
		if last != "" {
			return errors.New(last)
		}
		if !hasSession {
			return errors.New("нужен вход в кабинет или ключ доступа — нажмите «Войти»")
		}
		return errors.New("сервер не вернул узлы — проверьте подписку в кабинете")
	}
	opts := a.connectOptsLocked()
	mode := opts.Mode

	// Порядок ручного перебора: выбранный узел, затем остальные (до трёх).
	// Он же — запасной путь, если авто-конфиг не поднялся целиком.
	var cand []Node
	if node != nil {
		cand = append(cand, *node)
	}
	for _, n := range a.nodes {
		if (node == nil || n.ID != node.ID) && len(cand) < 3 {
			cand = append(cand, n)
		}
	}

	a.state.Connecting = true
	a.state.LastError = ""
	a.mu.Unlock()
	a.pushState()
	a.traySet(trayWait, "")

	var firstErr error

	// Авто-режим: один транспорт со всеми узлами. Xray observatory сам
	// проверяет задержки и направляет новые соединения на живой узел; при
	// падении локации TUN и sing-box не пересоздаются.
	if auto && len(autoLinks) > 0 {
		var lastErr error
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				coreLogf("клиент: авто-режим — повторный запуск транспорта")
				time.Sleep(500 * time.Millisecond)
			}
			err := a.engine.connectLinks(autoLinks, opts)
			if err != nil {
				lastErr = err
				a.engine.note(fmt.Sprintf("авто-режим (попытка %d): %v", attempt+1, err))
				if errors.Is(err, errXrayStuck) {
					break
				}
				continue
			}
			perr := probeTunnelNode(10 * time.Second)
			if perr == nil {
				a.mu.Lock()
				if seq != a.stopSeq {
					a.state.Connecting = false
					a.state.Connected = false
					a.mu.Unlock()
					a.engine.stop()
					return nil
				}
				a.setAutoDisplayLocked()
				a.state.Connecting = false
				a.state.Connected = true
				a.state.SessionStart = time.Now().Unix()
				a.state.Mode = mode
				a.state.LastError = ""
				a.restarts = nil
				uuid := ""
				if v, e := core.ParseVLESS(autoLinks[0]); e == nil {
					uuid = v.UUID
				}
				a.mu.Unlock()
				a.startTraffic()
				if uuid != "" {
					a.startSession(uuid, autoNodeID, "auto")
				}
				coreLogf("клиент: авто-режим подключён (%d узлов, %d транспортов)", len(a.nodes), len(autoLinks))
				a.traySet(trayOn, a.GetState().NodeName)
				return nil
			}
			lastErr = perr
			a.engine.note(fmt.Sprintf("авто-режим (попытка %d): проверка трафика не прошла: %v", attempt+1, perr))
			a.engine.stop()
		}
		firstErr = lastErr
	}

	for i, n := range cand {
		a.mu.Lock()
		// Пока проверяли узлы, пользователь мог нажать «Отключить».
		if seq != a.stopSeq {
			a.state.Connecting = false
			a.state.Connected = false
			a.mu.Unlock()
			return nil
		}
		link := a.pickLinkLocked(n.ID)
		a.mu.Unlock()
		if link == "" {
			continue
		}
		// Мёртвый узел отсекаем за 3 секунды. Раньше на него уходило до
		// 75 секунд ожидания Wintun, а потом ещё столько же на следующий:
		// человек видел «подключаюсь» несколько минут и сдавался.
		if rerr := endpointReachable(link, 3*time.Second); rerr != nil {
			a.engine.note(fmt.Sprintf("узел %s: %v", n.Name, rerr))
			if firstErr == nil {
				firstErr = rerr
			}
			continue
		}
		err := a.engine.connect(&n, link, opts)
		if err == nil {
			if perr := probeTunnelNode(6 * time.Second); perr != nil {
				a.engine.stop()
				err = perr
			}
		}
		// Подключение занимает секунды. Если за это время нажали «Отключить»,
		// гасим только что поднятое ядро и не показываем «Защищено».
		a.mu.Lock()
		cancelled := seq != a.stopSeq
		a.mu.Unlock()
		if cancelled {
			a.engine.stop()
			return nil
		}
		if err != nil {
			a.engine.note(fmt.Sprintf("узел %s не подошёл: %v", n.Name, err))
			if firstErr == nil {
				firstErr = err
			}
			// Зависший xray не лечится перебором узлов: каждый следующий
			// запуск снова упрётся в тот же процесс. Останавливаемся и
			// показываем «перезагрузите компьютер».
			if errors.Is(err, errXrayStuck) {
				break
			}
			continue
		}

		a.mu.Lock()
		if seq != a.stopSeq {
			a.state.Connecting = false
			a.state.Connected = false
			a.mu.Unlock()
			a.engine.stop()
			return nil
		}
		a.state.Connecting = false
		a.state.Connected = true
		if auto {
			// Транспорт поднят по конкретному узлу, но пользователь выбрал
			// «Авто»: оставляем режим и показываем быстрейшую локацию.
			a.setAutoDisplayLocked()
		} else {
			a.state.NodeID = n.ID
			a.state.NodeName = n.Name
			a.state.Country = n.Country
			a.state.Flag = n.Flag
			a.state.Ping = nodePing(n)
			a.state.Protocol = n.Protocol
		}
		a.state.SessionStart = time.Now().Unix()
		a.state.Mode = mode
		a.state.LastError = ""
		// Успешное подключение (в том числе вручную после серии обрывов)
		// начинает счёт перезапусков заново: иначе сторож быстро упирался бы
		// в лимит и оставлял человека без туннеля до перезапуска программы.
		a.restarts = nil
		a.mu.Unlock()
		if i > 0 && !auto {
			// Запоминаем рабочий узел, чтобы в следующий раз не перебирать заново.
			a.saveSplitNode(n.ID)
			a.pushState()
		}
		a.startTraffic()
		if v, err := core.ParseVLESS(link); err == nil {
			sessionNode, sessionProto := n.ID, n.Protocol
			if auto {
				sessionNode, sessionProto = autoNodeID, "auto"
			}
			a.startSession(v.UUID, sessionNode, sessionProto)
		}
		coreLogf("клиент: подключение установлено (%s)", n.Name)
		a.traySet(trayOn, n.Name)
		return nil
	}

	msg := "не удалось подключиться"
	if firstErr != nil {
		msg = firstErr.Error()
	}
	a.mu.Lock()
	if seq != a.stopSeq {
		a.state.Connecting = false
		a.state.Connected = false
		a.mu.Unlock()
		a.pushState()
		return nil
	}
	a.state.Connecting = false
	a.state.Connected = false
	a.state.LastError = msg
	a.mu.Unlock()
	a.pushState()
	a.traySet(trayOff, "")
	return errors.New(msg)
}

// endpointReachable — быстрый TCP-проба до сервера из ссылки подключения.
// Проверяем именно адрес из ссылки (а не Host/Port из каталога): у WS-варианта
// это wss.jbvpn.ru:443, у Reality — IP узла и его порт.
func endpointReachable(link string, timeout time.Duration) error {
	v, err := core.ParseVLESS(link)
	if err != nil {
		return nil // пусть connect покажет человеческую ошибку разбора
	}
	addr := net.JoinHostPort(v.Host, strconv.Itoa(v.Port))
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return fmt.Errorf("адрес %s недоступен (%v)", addr, err)
	}
	_ = c.Close()
	return nil
}

// probeNode проверяет, что узел действительно пропускает трафик. Запрос идёт
// в обход правил раздельного туннеля — через Clash-API sing-box, который дёргает
// сам outbound "proxy". Поэтому проверка честная и в режиме «только выбранные
// приложения» (обычный запрос из процесса JBVPN там ушёл бы напрямую).
func probeTunnelNode(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	// Сначала быстрый TCP-тест через SOCKS Xray: рукопожатие и CONNECT
	// занимают доли секунды и не зависят от HTTP/TLS до внешнего сайта.
	if err := probeSocksDial(2 * time.Second); err == nil {
		return nil
	}
	// Затем проверяем сам SOCKS HTTP-запросом: он показывает, что balancer
	// выбрал живой узел.
	if err := probeViaSocks(3 * time.Second); err == nil {
		return nil
	}

	var last error
	// Два независимых адреса: один может быть недоступен через конкретный узел.
	targets := []string{
		"http://www.gstatic.com/generate_204",
		"http://cp.cloudflare.com/generate_204",
	}
	for {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		if left > 2*time.Second {
			left = 2 * time.Second
		}
		for _, target := range targets {
			last = probeTunnelURL(left, target)
			if last == nil {
				return nil
			}
			if time.Now().After(deadline) {
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Последний шанс: socks мог подняться, пока мы ждали Clash API.
	if err := probeViaSocks(2 * time.Second); err == nil {
		return nil
	}
	if last == nil {
		last = errors.New("нет ответа от ядра")
	}
	return last
}

func probeTunnelOnce(timeout time.Duration) error {
	return probeTunnelURL(timeout, "http://www.gstatic.com/generate_204")
}

func probeTunnelURL(timeout time.Duration, target string) error {
	ms := timeout.Milliseconds()
	u := fmt.Sprintf("http://127.0.0.1:%d/proxies/proxy/delay?url=%s&timeout=%d",
		core.ClashPort, url.QueryEscape(target), ms)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer jbvpn")
	c := &http.Client{Timeout: timeout + 2*time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("ядро не отвечает (%v)", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusOK {
		// Clash-API отвечает 504, когда проверка через узел не уложилась в
		// таймаут: это не «шлюз», а «узел не ответил».
		if resp.StatusCode == http.StatusGatewayTimeout {
			return errors.New("узел не ответил за отведённое время (проверка трафика)")
		}
		return fmt.Errorf("узел не пропускает трафик (HTTP %d)", resp.StatusCode)
	}
	if !strings.Contains(string(body), "delay") {
		return fmt.Errorf("неожиданный ответ ядра: %s", strings.TrimSpace(string(body)))
	}
	return nil
}

// probeSocksDial проверяет туннель минимальным SOCKS5-рукопожатием и
// CONNECT к 1.1.1.1:443. Не ждёт HTTP/TLS и срабатывает за доли секунды.
func probeSocksDial(timeout time.Duration) error {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", core.SocksPort), timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))

	// Приветствие: SOCKS5, один метод — без авторизации.
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil {
		return err
	}
	if hello[0] != 0x05 || hello[1] != 0x00 {
		return errors.New("socks: метод авторизации отклонён")
	}

	// CONNECT 1.1.1.1:443 (IPv4, порт 0x01BB).
	req := []byte{0x05, 0x01, 0x00, 0x01, 1, 1, 1, 1, 0x01, 0xBB}
	if _, err := c.Write(req); err != nil {
		return err
	}
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return err
	}
	if head[1] != 0x00 {
		return fmt.Errorf("socks: CONNECT отклонён (код %d)", head[1])
	}
	switch head[3] {
	case 0x01: // IPv4
		_, err = io.ReadFull(c, make([]byte, 6))
	case 0x04: // IPv6
		_, err = io.ReadFull(c, make([]byte, 18))
	case 0x03: // домен
		var l [1]byte
		if _, err = io.ReadFull(c, l[:]); err == nil {
			_, err = io.ReadFull(c, make([]byte, int(l[0])+2))
		}
	default:
		return fmt.Errorf("socks: неизвестный тип адреса %d", head[3])
	}
	return err
}

// probeViaSocks проверяет туннель напрямую через локальный SOCKS Xray.
// Нужен как резерв, если Clash API sing-box ещё не поднялся или подвис.
func probeViaSocks(timeout time.Duration) error {
	pu, err := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", core.SocksPort))
	if err != nil {
		return err
	}
	tr := &http.Transport{
		Proxy:             http.ProxyURL(pu),
		DisableKeepAlives: true,
	}
	deadline := time.Now().Add(timeout)
	var last error
	for _, target := range []string{
		"http://www.gstatic.com/generate_204",
		"http://cp.cloudflare.com/generate_204",
	} {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		c := &http.Client{Transport: tr, Timeout: left}
		resp, err := c.Get(target)
		if err != nil {
			last = err
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return nil
		}
		last = fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if last == nil {
		last = errors.New("socks не ответил")
	}
	return last
}

func (a *App) Disconnect() error {
	// Сначала помечаем туннель выключенным и увеличиваем stopSeq. Сторож ядра
	// мог уже запустить переподключение — по новому номеру он поймёт, что это
	// было ручное отключение, и не станет поднимать соединение обратно.
	a.mu.Lock()
	if a.state.Disconnecting {
		a.mu.Unlock()
		return nil
	}
	a.stopSeq++
	a.state.Connected = false
	a.state.Connecting = false
	a.state.Disconnecting = true
	a.state.LastError = ""
	a.state.Mode = ""
	a.mu.Unlock()
	// Сразу показываем «Отключаемся…»: engine.stop() может занимать секунды,
	// и без этого состояния пользователь жмёт кнопку повторно.
	a.pushState()

	// Закрываем цикл статистики до остановки ядра: иначе сторож в этот момент
	// увидит «нет ответа от ядра» и попытается перезапустить его.
	a.stopTraffic()
	a.stopSession()
	a.engine.stop()
	coreLogf("клиент: ручное отключение")
	// Уборка старых JBVPN* — в фоне, чтобы не тормозить следующее подключение.
	go func() {
		time.Sleep(2 * time.Second)
		cleanupTunRoutes()
		if msg := repairAllTunAdaptersExcept(a.engine.tunIface()); msg != "" {
			coreLogf("TUN cleanup: %s", msg)
		}
	}()
	a.traySet(trayOff, "")
	a.mu.Lock()
	a.state.Disconnecting = false
	a.mu.Unlock()
	a.pushState()
	return nil
}

func (a *App) Toggle() error {
	a.mu.Lock()
	if a.state.Disconnecting {
		a.mu.Unlock()
		return nil
	}
	// Если идёт переподключение, кнопка/трей должны останавливать его, а не
	// запускать ещё одно соединение поверх.
	on := a.state.Connected || a.state.Connecting
	a.mu.Unlock()
	if on {
		return a.Disconnect()
	}
	return a.Connect()
}

func (a *App) Refresh() error {
	a.pushState()
	return a.reload()
}

func (a *App) Version() string { return appVersion }

// BuildDate отдаёт дату сборки: интерфейс показывает её в «О программе»
// вместо зашитой в разметку даты, которая отставала от релиза.
func (a *App) BuildDate() string { return appBuild }

// LastLog отдаёт хвост лога ядра — им интерфейс объясняет, почему не вышло
// подключиться.
func (a *App) LastLog() string {
	raw, err := os.ReadFile(logPath())
	if err != nil {
		return ""
	}
	s := string(raw)
	if len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	return strings.TrimSpace(s)
}

func (a *App) GetSettings() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]any, len(a.settings))
	for k, v := range a.settings {
		out[k] = v
	}
	return out
}

func (a *App) SetSetting(key string, value any) error {
	if key == "autostart" {
		if on, ok := value.(bool); ok {
			if err := setAutostart(on); err != nil {
				return err
			}
		}
	}
	a.mu.Lock()
	a.settings[key] = value
	cp := make(map[string]any, len(a.settings))
	for k, v := range a.settings {
		cp[k] = v
	}
	a.mu.Unlock()
	return saveSettings(cp)
}

func (a *App) SetSplitMode(mode string) error {
	return a.SetSetting("splitMode", mode)
}

func (a *App) SetAppSelected(path string, sel bool) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	k := appKey(path)

	a.mu.Lock()
	paths, set := a.splitAppsLocked()
	if sel {
		if !set[k] {
			paths = append(paths, path)
			set[k] = true
		}
	} else {
		kept := paths[:0]
		for _, p := range paths {
			if appKey(p) != k {
				kept = append(kept, p)
			}
		}
		paths = kept
	}
	arr := make([]any, len(paths))
	for i, p := range paths {
		arr[i] = p
	}
	a.settings["selectedApps"] = arr
	// Зеркалим в кэш, чтобы окно «Приложения» не ждало повторного скана.
	for i := range a.apps {
		if appKey(a.apps[i].Path) == k {
			a.apps[i].Selected = sel
		}
	}
	cp := make(map[string]any, len(a.settings))
	for kk, v := range a.settings {
		cp[kk] = v
	}
	a.mu.Unlock()

	return saveSettings(cp)
}

// ReapplySplit перезапускает туннель, если он поднят: правила раздельного
// туннеля и режим «только выбранные / все, кроме выбранных» записываются в
// конфиг ядра в момент подключения. Без перезапуска переключение галочек
// ни на что не влияло — окно показывало новое число приложений, а трафик
// продолжал идти по старым правилам.
func (a *App) ReapplySplit() (bool, error) {
	a.mu.Lock()
	on := a.state.Connected
	a.mu.Unlock()
	if !on {
		return false, nil
	}
	if err := a.Disconnect(); err != nil {
		return false, err
	}
	if err := a.Connect(); err != nil {
		return false, err
	}
	return true, nil
}

// ---------- служебные действия интерфейса ----------

// OpenLogs открывает папку с логом ядра — по логу видно, почему не поднялся
// туннель (несовпадение ключей, закрытый порт, блокировка провайдера).
func (a *App) OpenLogs() error {
	dir := appDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return openPath(dir)
}

// Elevate перезапускает программу с правами администратора и сразу подключает
// сохранённый узел (флаг --connect). Нужно для режимов TUN и Mixed.
func (a *App) Elevate() error {
	if err := elevate("--connect"); err != nil {
		return err
	}
	// Права выданы, elevated-копия уже стартует. Старый процесс обязан выйти:
	// он держит single-instance lock, и без этого новая копия молча завершалась
	// — снаружи это выглядело как «TUN не подключается».
	a.mu.Lock()
	wasConnected := a.state.Connected
	a.mu.Unlock()
	if wasConnected {
		_ = a.Disconnect()
	} else {
		a.engine.stop()
	}
	a.mu.Lock()
	a.forceQuit = true
	a.mu.Unlock()
	go func() {
		time.Sleep(500 * time.Millisecond)
		if a.ctx != nil {
			runtime.Quit(a.ctx)
			return
		}
		os.Exit(0)
	}()
	return nil
}

// ResetSettings возвращает настройки оболочки к состоянию после установки.
func (a *App) ResetSettings() (map[string]any, error) {
	def := defaultSettings()
	a.mu.Lock()
	a.settings = def
	a.mu.Unlock()
	_ = setAutostart(true)
	if err := saveSettings(def); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(def))
	for k, v := range def {
		out[k] = v
	}
	return out, nil
}

// latestInfo — то, что сайт отдаёт в /download/latest.json.
type latestInfo struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	Notes   string `json:"notes"`
}

// CheckUpdate сверяет версию с latest.json на сайте и возвращает текст для
// интерфейса. Сеть недоступна — тоже текст, без паники.
func (a *App) CheckUpdate() string {
	return fmt.Sprint(a.CheckUpdateInfo()["message"])
}

// CheckUpdateInfo — машинночитаемый ответ для кнопки «Проверить обновления».
// Если версия новее, интерфейс сам откроет страницу загрузки.
func (a *App) CheckUpdateInfo() map[string]any {
	li, err := a.fetchLatest()
	if err != nil {
		return map[string]any{
			"ok":      false,
			"current": appVersion,
			"message": "Не удалось проверить обновления: " + netErrText(err) + ".",
		}
	}
	newer := cmpVersion(li.Version, appVersion) > 0
	msg := "У вас последняя версия " + appVersion + "."
	if newer {
		msg = "Доступна версия " + li.Version + " — открываю страницу загрузки."
		if li.Notes != "" {
			msg += " " + li.Notes
		}
	}
	return map[string]any{
		"ok":      true,
		"current": appVersion,
		"version": li.Version,
		"newer":   newer,
		"url":     "https://jbvpn.ru/download.html",
		"notes":   li.Notes,
		"message": msg,
	}
}

// OpenURL открывает ссылку в системном браузере.
func (a *App) OpenURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("пустой адрес")
	}
	if a.ctx == nil {
		return errors.New("окно ещё не готово")
	}
	runtime.BrowserOpenURL(a.ctx, raw)
	return nil
}

func (a *App) OpenSupport() {
	// Telegram в РФ часто недоступен, поэтому основной канал — почта поддержки.
	a.OpenSupportEmail()
}

func (a *App) OpenSupportEmail() {
	_ = a.OpenURL("mailto:support@jbvpn.ru?subject=" +
		url.QueryEscape("JB VPN: диагностика подключения") +
		"&body=" + url.QueryEscape("Опишите проблему и приложите файл диагностики, который сохранил клиент."))
}

func (a *App) OpenDownload() {
	_ = a.OpenURL("https://jbvpn.ru/download.html")
}

// Diagnostics — отчёт для пользователя: IP узлов, порты, ссылки и ключи скрыты.
func (a *App) Diagnostics() string { return a.diagnosticsReport(true) }

// diagnosticsFull — полный отчёт для поддержки: с адресами узлов и деталями.
// Наружу он не показывается и не сохраняется, уходит только через API поддержки.
func (a *App) diagnosticsFull() string { return a.diagnosticsReport(false) }

func (a *App) diagnosticsReport(redact bool) string {
	a.mu.Lock()
	st := a.state
	nodes := append([]Node(nil), a.nodes...)
	email := st.Email
	splitMode, _ := a.settings["splitMode"].(string)
	selected := len(a.selectedAppsLocked())
	autoOn, _ := a.settings["autoServer"].(bool)
	autoFailover, _ := a.settings["autoFailover"].(bool)
	probeSec := settingNum(a.settings["probeIntervalSec"])
	autoLinks := 0
	if autoOn {
		autoLinks = len(a.autoLinksLocked())
	}
	a.mu.Unlock()

	emailOut := email
	if redact {
		emailOut = maskEmail(email)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "JB VPN Windows — диагностика\n")
	fmt.Fprintf(&b, "Время: %s\n", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "Версия: %s (%s), x64\n", appVersion, appBuild)
	if out, err := runHiddenC("cmd", "/c", "ver"); err == nil {
		if line := strings.TrimSpace(out); line != "" {
			fmt.Fprintf(&b, "Windows: %s\n", line)
		}
	}
	fmt.Fprintf(&b, "Аккаунт: %s\n", emailOut)
	fmt.Fprintf(&b, "Тариф: %s, до %s\n", st.Plan, st.Expires)
	fmt.Fprintf(&b, "Режим: %s, узел: %s (%s)\n", st.Mode, st.NodeName, st.NodeID)
	fmt.Fprintf(&b, "Состояние: connected=%v connecting=%v hasSession=%v hasKey=%v\n",
		st.Connected, st.Connecting, st.HasSession, st.HasKey)
	if st.LastError != "" {
		fmt.Fprintf(&b, "Последняя ошибка: %s\n", st.LastError)
	}
	fmt.Fprintf(&b, "Узлов: %d\n", len(nodes))
	for _, n := range nodes {
		if redact {
			fmt.Fprintf(&b, "  - %s (%s): ping=%d\n", n.Name, n.ID, n.Ping)
		} else {
			fmt.Fprintf(&b, "  - %s (%s) %s:%d ping=%d\n", n.Name, n.ID, n.Host, n.Port, n.Ping)
		}
	}
	fmt.Fprintf(&b, "Авто-режим: %v, failover=%v, проверка=%d с, транспортов=%d\n",
		autoOn, autoFailover, probeSec, autoLinks)
	fmt.Fprintf(&b, "Раздельный туннель: режим=%s, приложений=%d\n", splitMode, selected)

	fmt.Fprintf(&b, "xray.exe: %v\n", processAlive("xray.exe"))
	fmt.Fprintf(&b, "sing-box.exe: %v\n", processAlive("sing-box.exe"))
	if iface := a.engine.tunIface(); iface != "" {
		exists, enabled := tunAdapterInfo(iface)
		fmt.Fprintf(&b, "TUN %s: exists=%v enabled=%v\n", iface, exists, enabled)
	}
	for _, p := range []int{10809, 10819, core.SBTestPort, 19090} {
		fmt.Fprintf(&b, "Порт %d: %v\n", p, diagPortOpen(p))
	}

	fmt.Fprintf(&b, "\nВердикт: %s\n", diagVerdict(st, len(nodes)))
	b.WriteString("\nПоследние строки лога:\n")
	b.WriteString(diagLogTail(50, redact))
	out := b.String()
	if redact {
		out = redactDiag(out)
	}
	return out
}

// SendDiagnostics отправляет полный отчёт в поддержку через наш API, а
// пользователю оставляет только обезличенную копию файла. Telegram не нужен.
func (a *App) SendDiagnostics() (string, error) {
	path, err := a.SaveDiagnostics()
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	sess := a.session
	st := a.state
	a.mu.Unlock()
	if sess == nil || strings.TrimSpace(sess.Token) == "" {
		return path, errors.New("отчёт сохранён, но для автоматической отправки нужен вход в аккаунт. Пришлите файл на support@jbvpn.ru")
	}
	body := map[string]any{
		"version": appVersion,
		"device":  "Windows PC",
		"os":      "Windows",
		"node":    st.NodeName,
		"message": "Диагностика JB VPN Windows (кнопка «Отправить в поддержку»)",
		"body":    a.diagnosticsFull(),
	}
	id, err := NewAPI().WithToken(sess.Token).SendReport(body)
	if err != nil {
		coreLogf("клиент: диагностика не отправлена: %v", err)
		return path, fmt.Errorf("отчёт сохранён: %s. Автоматически отправить не удалось (%v) — пришлите файл на support@jbvpn.ru", path, err)
	}
	coreLogf("клиент: диагностика отправлена в поддержку, отчёт #%d", id)
	return fmt.Sprintf("Отчёт #%d отправлен в поддержку. Обезличенная копия сохранена: %s", id, path), nil
}

func diagVerdict(st State, nodeCount int) string {
	low := strings.ToLower(st.LastError)
	switch {
	case strings.Contains(low, "слот") || strings.Contains(low, "устройств"):
		return "занят слот устройства. Откройте личный кабинет → «Устройства», отвяжите любое устройство и подключитесь снова."
	case strings.Contains(low, "xray") && strings.Contains(low, "завис"):
		return "ядро xray зависло. Перезагрузите компьютер; если повторится — нажмите «Отправить в поддержку»."
	case strings.Contains(low, "сервер не вернул узлы") || nodeCount == 0:
		return "сервер не вернул список узлов. Проверьте подписку и слот в кабинете; если не помогает — нажмите «Отправить в поддержку»."
	case !st.HasSession && !st.HasKey:
		return "нет входа в аккаунт или ключа. Войдите в аккаунт и повторите подключение."
	case st.Connected:
		return "подключение активно. Если IP не меняется — проверьте раздельный туннель и антивирус."
	default:
		return "подключение не активно; нажмите «Отправить в поддержку», если ошибка повторяется."
	}
}

func diagPortOpen(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 350*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

var (
	reDiagLink = regexp.MustCompile(`(?i)vless://[^\s"']+`)
	reDiagUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reDiagSec  = regexp.MustCompile(`(?i)\b(token|password|pass|secret|auth|key)\s*=\s*[^ \t\r\n]+`)
	reDiagIPv4 = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reDiagIPv6 = regexp.MustCompile(`(?i)(?:\b(?:[0-9a-f]{1,4}:){2,7}:(?:[0-9a-f]{1,4})?\b|\b(?:[0-9a-f]{1,4}:){3,7}[0-9a-f]{1,4}\b)`)
)

func redactDiag(s string) string {
	s = reDiagLink.ReplaceAllString(s, "<ссылка>")
	s = reDiagUUID.ReplaceAllString(s, "<uuid>")
	s = reDiagSec.ReplaceAllString(s, "$1=<скрыто>")
	s = reDiagIPv4.ReplaceAllString(s, "***.***.***.***")
	s = reDiagIPv6.ReplaceAllString(s, "<ipv6>")
	return s
}

func maskEmail(s string) string {
	at := strings.LastIndex(s, "@")
	if at <= 0 {
		return s
	}
	name := s[:at]
	if len(name) > 1 {
		name = name[:1] + "***"
	} else {
		name = "***"
	}
	return name + s[at:]
}

func diagLogTail(maxLines int, redact bool) string {
	data, err := os.ReadFile(logPath())
	if err != nil {
		return "лог недоступен: " + err.Error()
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	text = strings.Join(lines, "\n")
	if redact {
		text = redactDiag(text)
	}
	return text
}

func (a *App) CopyDiagnostics() error {
	if a.ctx == nil {
		return errors.New("окно ещё не готово")
	}
	runtime.ClipboardSetText(a.ctx, a.Diagnostics())
	return nil
}

// SaveDiagnostics сохраняет отчёт в папку клиента и кладёт путь в буфер.
func (a *App) SaveDiagnostics() (string, error) {
	dir := filepath.Join(appDir(), "diagnostics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "jbvpn-diag-"+time.Now().Format("20060102-150405")+".txt")
	if err := os.WriteFile(path, []byte(a.Diagnostics()), 0o600); err != nil {
		return "", err
	}
	if a.ctx != nil {
		runtime.ClipboardSetText(a.ctx, path)
	}
	return path, nil
}

// ShareDiagnostics оставлен для совместимости со старым интерфейсом:
// теперь это отправка на наш API, а не открытие Telegram.
func (a *App) ShareDiagnostics() (string, error) {
	return a.SendDiagnostics()
}

func (a *App) OpenDiagnosticsFolder() error {
	dir := filepath.Join(appDir(), "diagnostics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return openPath(dir)
}

// latestFallbacks — зеркала для проверки обновлений. Первый адрес — основной;
// если провайдер режет DNS или соединение, пробуем www и короткий http-адрес
// (он всё равно уходит на https редиректом).
var latestFallbacks = []string{
	"https://jbvpn.ru/download/latest.json",
	"https://www.jbvpn.ru/download/latest.json",
	"https://jbvpn.online/download/latest.json",
	"https://art.jbvpn.ru/download/latest.json",
}

// autoUpdateCheck — «тихая» проверка обновлений при старте. Настройка
// autoUpdate раньше только сохранялась: переключатель обещал проверку раз в
// сутки, но её никто не делал. Теперь при включённой настройке раз в 24 часа
// спрашиваем latest.json и, если версия новее, присылаем окну событие update.
// Ошибки сети намеренно глотаем: тихая проверка не должна мешать запуску.
func (a *App) autoUpdateCheck() {
	a.mu.Lock()
	on, _ := a.settings["autoUpdate"].(bool)
	last := settingNum(a.settings["updateCheckedAt"])
	a.mu.Unlock()
	if !on {
		return
	}
	now := time.Now().Unix()
	if last > 0 && now-last < 24*3600 {
		return
	}

	// Отметку времени ставим до запроса, чтобы недоступная сеть не заставляла
	// дёргать её на каждом запуске.
	a.mu.Lock()
	a.settings["updateCheckedAt"] = float64(now)
	cp := make(map[string]any, len(a.settings))
	for k, v := range a.settings {
		cp[k] = v
	}
	a.mu.Unlock()
	_ = saveSettings(cp)

	li, err := a.fetchLatest()
	if err != nil || li.Version == "" {
		return
	}
	if cmpVersion(li.Version, appVersion) <= 0 {
		return
	}
	msg := "Доступна версия " + li.Version + " — скачать на jbvpn.ru/download"
	if li.Notes != "" {
		msg += ". " + li.Notes
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "update", msg)
	}
}

// settingNum приводит значение из настроек (JSON-число приходит float64)
// к int64.
func settingNum(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

// fetchLatest пробует несколько путей: напрямую, затем через локальный
// mixed-порт ядра (когда пользователь подключён, а прямой запрос блокируется
// kill switch'ем или провайдером). Ошибку возвращаем последнюю — она и
// попадает в текст для пользователя.
func (a *App) fetchLatest() (latestInfo, error) {
	a.mu.Lock()
	connected := a.state.Connected
	a.mu.Unlock()

	clients := []*http.Client{updateClient(nil)}
	if connected {
		proxyURL := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", core.SBTestPort)}
		clients = append(clients, updateClient(proxyURL))
	}

	var lastErr error
	for _, cl := range clients {
		for _, base := range latestFallbacks {
			u := base + "?t=" + fmt.Sprint(time.Now().Unix())
			req, err := http.NewRequest(http.MethodGet, u, nil)
			if err != nil {
				lastErr = err
				continue
			}
			// Свой User-Agent: часть фильтров на стороне провайдера рвёт
			// соединение именно на «Go-http-client», и проверка падала без
			// внятной причины.
			req.Header.Set("User-Agent", "JBVpn-Windows/"+appVersion)
			req.Header.Set("Cache-Control", "no-cache")

			resp, err := cl.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			var li latestInfo
			decErr := json.NewDecoder(resp.Body).Decode(&li)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
				continue
			}
			if decErr != nil || li.Version == "" {
				lastErr = errors.New("не удалось прочитать ответ сайта")
				continue
			}
			return li, nil
		}
	}
	if lastErr == nil {
		lastErr = errors.New("нет связи с сайтом")
	}
	return latestInfo{}, lastErr
}

// updateClient — клиент проверки обновлений: короткий таймаут и без
// «залипания» на мёртвом соединении.
func updateClient(proxy *url.URL) *http.Client {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 6 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 6 * time.Second,
		MaxIdleConns:        2,
		IdleConnTimeout:     10 * time.Second,
	}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	return &http.Client{Transport: tr, Timeout: 9 * time.Second}
}

// netErrText переводит сетевую ошибку в понятную фразу и оставляет короткую
// техническую причину в скобках — по ней видно, что именно не так (DNS,
// таймаут, сертификат), без «нет связи» на всё подряд.
func netErrText(err error) string {
	if err == nil {
		return "нет связи с сайтом"
	}
	raw := err.Error()
	var nerr net.Error
	switch {
	case errors.As(err, &nerr) && nerr.Timeout():
		return "сайт не ответил вовремя (таймаут)"
	case strings.Contains(raw, "no such host"),
		strings.Contains(raw, "server misbehaving"),
		strings.Contains(raw, "lookup "):
		return "не удалось разрешить имя jbvpn.ru — проверьте DNS или отключите VPN и повторите"
	case strings.Contains(raw, "certificate"), strings.Contains(raw, "x509"):
		return "ошибка сертификата сайта — проверьте дату и время в Windows"
	case strings.Contains(raw, "connection refused"),
		strings.Contains(raw, "connection reset"),
		strings.Contains(raw, "EOF"):
		return "соединение с сайтом оборвано — возможно, мешает провайдер или антивирус"
	}
	if len(raw) > 120 {
		raw = raw[:120] + "…"
	}
	return "нет связи с сайтом (" + raw + ")"
}

// cmpVersion сравнивает версии вида 1.10.1 (a>b → 1, a<b → -1, равны → 0).
func cmpVersion(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			fmt.Sscanf(pa[i], "%d", &x)
		}
		if i < len(pb) {
			fmt.Sscanf(pb[i], "%d", &y)
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// ---------- окно ----------

func (a *App) WinMin() {
	if a.ctx != nil {
		runtime.WindowMinimise(a.ctx)
	}
}

func (a *App) WinMax() {
	if a.ctx != nil {
		runtime.WindowToggleMaximise(a.ctx)
	}
}

func (a *App) WinClose() {
	// Кастомный крестик должен вести себя как системный: при включённой
	// настройке «Сворачивать в трей» окно скрывается, а туннель остаётся жив.
	a.mu.Lock()
	hide := false
	if v, ok := a.settings["tray"].(bool); ok {
		hide = v
	}
	if a.forceQuit {
		hide = false
	}
	a.mu.Unlock()
	if hide && a.ctx != nil {
		runtime.WindowHide(a.ctx)
		return
	}
	a.mu.Lock()
	a.forceQuit = true
	a.mu.Unlock()
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
}

// ---------- внутреннее ----------

// fastestNodeLocked — живой узел с наименьшим пингом. Вызывать под a.mu.
// Авто-выбор сначала ищет среди живых и не деградировавших узлов; если таких
// нет, разрешает деградировавшие, и только потом — любой первый.
func (a *App) fastestNodeLocked() *Node {
	pick := func(allowDegraded bool) int {
		best := -1
		for i := range a.nodes {
			n := &a.nodes[i]
			if !n.Online {
				continue
			}
			if !allowDegraded && n.Degraded {
				continue
			}
			if best < 0 {
				best = i
				continue
			}
			pi, pb := nodePing(*n), nodePing(a.nodes[best])
			if pi > 0 && (pb == 0 || pi < pb) {
				best = i
			}
		}
		return best
	}
	best := pick(false)
	if best < 0 {
		best = pick(true)
	}
	if best < 0 && len(a.nodes) > 0 {
		best = 0
	}
	if best < 0 {
		return nil
	}
	return &a.nodes[best]
}

// setAutoDisplayLocked показывает в карточке «Авто» быстрейшую локацию.
// Вызывать под a.mu.
func (a *App) setAutoDisplayLocked() {
	a.state.NodeName = "Авто"
	a.state.Country = "быстрейшая локация"
	a.state.Flag = "⚡"
	a.state.Protocol = "Авто · failover"
	a.state.Ping = 0
	if best := a.fastestNodeLocked(); best != nil {
		a.state.NodeName = "Авто · " + best.Name
		a.state.Country = best.Country
		a.state.Flag = best.Flag
		a.state.Ping = nodePing(*best)
	}
}

// autoModeLocked — включён ли авто-режим (псевдо-узел «Авто»).
func (a *App) autoModeLocked() bool {
	if a.state.NodeID == autoNodeID {
		return true
	}
	on, _ := a.settings["autoServer"].(bool)
	return on && a.state.NodeID == ""
}

// autoLinksLocked собирает ссылки всех локаций для авто-режима. Если протокол
// не задан вручную, берём и Reality, и WS: так блокировка одного транспорта
// не оставляет пользователя без VPN.
func (a *App) autoLinksLocked() []string {
	proto, _ := a.settings["proto"].(string)
	// Авто-выбор: сначала только живые и не деградировавшие узлы (по данным
	// /config: online + degraded/latency_ms/loss_pct с billing). Если таких нет
	// или у них нет ссылок под выбранный протокол — разрешаем деградировавшие,
	// затем все, чтобы не остаться без транспорта.
	healthy := make([]Node, 0, len(a.nodes))
	online := make([]Node, 0, len(a.nodes))
	for _, n := range a.nodes {
		if n.Online {
			online = append(online, n)
		}
		if n.Online && !n.Degraded {
			healthy = append(healthy, n)
		}
	}
	tiers := [][]Node{healthy, online, append([]Node(nil), a.nodes...)}
	seen := map[string]bool{}
	for _, src := range tiers {
		if len(src) == 0 {
			continue
		}
		ns := append([]Node(nil), src...)
		sort.SliceStable(ns, func(i, j int) bool {
			pi, pj := nodePing(ns[i]), nodePing(ns[j])
			if pi <= 0 {
				pi = 1 << 30
			}
			if pj <= 0 {
				pj = 1 << 30
			}
			return pi < pj
		})
		out := make([]string, 0, len(ns)*2)
		add := func(s string) {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		for _, n := range ns {
			switch proto {
			case "vless":
				add(a.links[n.ID])
			case "ws":
				add(a.linksWS[n.ID])
			default:
				add(a.links[n.ID])
				add(a.linksWS[n.ID])
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// currentLinksLocked — ссылки для мягкого перезапуска транспорта после смены
// сети. В авто-режиме это все узлы, при ручном выборе — выбранный и его WS.
func (a *App) currentLinksLocked() []string {
	if a.autoModeLocked() {
		return a.autoLinksLocked()
	}
	link := a.pickLinkLocked(a.state.NodeID)
	if link == "" {
		return nil
	}
	out := []string{link}
	if ws := a.linksWS[a.state.NodeID]; ws != "" && ws != link {
		out = append(out, ws)
	}
	return out
}

func (a *App) currentNodeLocked() *Node {
	if len(a.nodes) == 0 {
		return nil
	}
	if a.state.NodeID != "" && a.state.NodeID != autoNodeID {
		for i := range a.nodes {
			if a.nodes[i].ID == a.state.NodeID {
				return &a.nodes[i]
			}
		}
	}
	// Без явного выбора — лучший по пингу среди доступных.
	if best := a.fastestNodeLocked(); best != nil {
		return best
	}
	return nil
}

// splitModeLocked переводит режим интерфейса ("only"/"exclude") в термины
// ядра ("include"/"exclude"): в ядре "include" — в туннель идут только
// выбранные приложения.
func (a *App) splitModeLocked() string {
	v, _ := a.settings["splitMode"].(string)
	if v == "exclude" {
		return "exclude"
	}
	return "include"
}

func (a *App) selectedAppsLocked() []string {
	paths, _ := a.splitAppsLocked()
	return paths
}

// appKey — ключ сравнения путей: Windows не различает регистр, а один и тот
// же exe может прийти из реестра и из списка процессов в разном виде.
func appKey(p string) string {
	return strings.ToLower(strings.TrimSpace(p))
}

// splitAppsLocked разбирает сохранённый список выбранных приложений.
// Возвращает пути в исходном виде и множество нормализованных ключей.
// Вызывать под a.mu.
func (a *App) splitAppsLocked() ([]string, map[string]bool) {
	sel := map[string]bool{}
	var paths []string

	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := appKey(s)
		if sel[k] {
			return
		}
		sel[k] = true
		paths = append(paths, s)
	}

	switch v := a.settings["selectedApps"].(type) {
	case []any:
		for _, it := range v {
			if s, ok := it.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range v {
			add(s)
		}
	}
	return paths, sel
}

// pickLinkLocked выбирает транспорт узла с учётом настройки «Протокол»:
// vless — только Reality, ws — только WebSocket, auto — что есть, начиная с
// Reality (у него стабильнее обход блокировок). Вызывать под a.mu.
func (a *App) pickLinkLocked(id string) string {
	proto, _ := a.settings["proto"].(string)
	switch proto {
	case "ws":
		if v := a.linksWS[id]; v != "" {
			return v
		}
	case "vless":
		if v := a.links[id]; v != "" {
			return v
		}
	}
	if v := a.links[id]; v != "" {
		return v
	}
	return a.linksWS[id]
}

func (a *App) saveSplitNode(id string) {
	a.mu.Lock()
	cp := make(map[string]any, len(a.settings))
	for k, v := range a.settings {
		cp[k] = v
	}
	a.mu.Unlock()
	cp["node"] = id
	_ = saveSettings(cp)
}

// runSelfTest — проверка бэкенда без окна (в CI гоняется под wine).
func runSelfTest() {
	res := map[string]any{
		"version":  appVersion,
		"exe":      exePath(),
		"settings": loadSettings(),
		"singbox":  findSingBox(),
	}
	if s := LoadSession(); s != nil && s.Token != "" {
		res["session"] = map[string]any{"email": s.Email, "node": s.Node}
	} else {
		res["session"] = nil
	}
	res["core"] = coreSelfTest()
	res["netsig"] = netSignature()
	apps := scanApps()
	res["apps"] = len(apps)
	if len(apps) > 0 {
		res["appsSample"] = apps[0]
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	os.Stdout.Write(b)
	os.Stdout.WriteString("\n")
}

// ---------- вход в личный кабинет ----------

// keyName — как подписать узел, полученный из ссылки-ключа.
func keyName(v *core.VLESS) string {
	if v.Label != "" {
		return v.Label
	}
	return v.Host
}

// Login входит в аккаунт jbvpn.ru тем же паролем, что на сайте и в боте.
func (a *App) Login(email, password string) (map[string]any, error) {
	token, mail, err := NewAPI().Login(email, password)
	if err != nil {
		return nil, err
	}
	if mail == "" {
		mail = strings.TrimSpace(email)
	}
	if err := SaveSession(token, mail); err != nil {
		return nil, err
	}
	res := map[string]any{"ok": true, "email": mail}
	if err := a.reload(); err != nil {
		res["warning"] = err.Error()
	}
	a.pushState()
	return res, nil
}

// VerifyEmail подтверждает почту кодом из письма и сразу входит.
func (a *App) VerifyEmail(email, code string) (map[string]any, error) {
	token, mail, err := NewAPI().VerifyEmail(email, code)
	if err != nil {
		return nil, err
	}
	if mail == "" {
		mail = strings.TrimSpace(email)
	}
	if err := SaveSession(token, mail); err != nil {
		return nil, err
	}
	res := map[string]any{"ok": true, "email": mail}
	if err := a.reload(); err != nil {
		res["warning"] = err.Error()
	}
	a.pushState()
	return res, nil
}

// Register создаёт аккаунт. needVerify=true — дальше нужен код из письма.
func (a *App) Register(email, password string) (map[string]any, error) {
	need, err := NewAPI().Register(email, password)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"ok": true, "needVerify": need, "email": strings.TrimSpace(email)}
	if !need {
		// Почта не требуется (SMTP выключен) — сессия уже сохранена.
		if err := a.reload(); err != nil {
			res["warning"] = err.Error()
		}
		a.pushState()
	}
	return res, nil
}

// ResendCode — новый код подтверждения почты.
func (a *App) ResendCode(email string) error {
	return NewAPI().ResendCode(email)
}

// RequestReset — код для сброса пароля.
func (a *App) RequestReset(email string) error {
	return NewAPI().ResetRequest(email)
}

// Logout отключает туннель и забывает токен.
func (a *App) Logout() error {
	if err := a.Disconnect(); err != nil {
		return err
	}
	if err := ClearSession(); err != nil {
		return err
	}
	if err := a.reload(); err != nil {
		return err
	}
	a.pushState()
	return nil
}

// SetAccessKey принимает ссылку vless:// (ключ доступа) и подключает по ней
// без аккаунта. Ключ хранится под DPAPI в %LOCALAPPDATA%\JBVPN\key.bin.
func (a *App) SetAccessKey(link string) (map[string]any, error) {
	link = strings.TrimSpace(link)
	if link == "" {
		return nil, errors.New("вставьте ссылку-ключ (vless://…)")
	}
	low := strings.ToLower(link)
	if !strings.HasPrefix(low, "vless://") {
		// Часто копируют «vless://…» из письма с переносами строк — чистим.
		if i := strings.Index(low, "vless://"); i > 0 {
			link = link[i:]
		} else {
			return nil, errors.New("ключ должен начинаться с vless://")
		}
	}
	link = strings.Join(strings.Fields(link), "")
	v, err := core.ParseVLESS(link)
	if err != nil {
		return nil, err
	}
	if v.Host == "" || v.UUID == "" {
		return nil, errors.New("в ключе нет адреса или UUID — скопируйте ссылку целиком")
	}
	if err := SaveKeyLink(link); err != nil {
		return nil, err
	}
	// Аккаунт главнее ключа: если человек уже вошёл, ключ станет запасным.
	a.mu.Lock()
	hasSession := a.state.HasSession
	a.mu.Unlock()
	if err := a.reload(); err != nil {
		return nil, err
	}
	a.pushState()
	res := map[string]any{"ok": true, "host": v.Host, "port": v.Port,
		"name": keyName(v), "used": !hasSession}
	return res, nil
}

// ClearAccessKey удаляет сохранённый ключ.
func (a *App) ClearAccessKey() error {
	if err := a.Disconnect(); err != nil {
		return err
	}
	if err := ClearKeyLink(); err != nil {
		return err
	}
	if err := a.reload(); err != nil {
		return err
	}
	a.pushState()
	return nil
}

// OpenCabinet открывает личный кабинет на сайте в браузере.
func (a *App) OpenCabinet() error {
	return openPath("https://jbvpn.online/cabinet.html")
}
