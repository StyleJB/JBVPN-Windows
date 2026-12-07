package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"jbvpn/win/internal/core"
)

// ---------- Smart Node: задержка до узлов и автовыбор ----------
//
// Задержку меряем сами: TCP-рукопожатие до порта узла. Серверная метрика
// (latency_ms) — это замер со стороны узла, она не показывает, насколько
// узел далёк от конкретного пользователя. Клиентская цифра честнее, поэтому
// при выборе узла она главная, а серверная — запасная.

const (
	autoNodeLabel = "Авто · лучший узел"
	pingEvery     = 20 * time.Minute
	pingTimeout   = 3 * time.Second
	pingAttempts  = 2
	// wsPenalty — надбавка к замеру, снятому через резервный транспорт
	// VLESS+WS+TLS. Прямой Reality всегда предпочтительнее: WS идёт через
	// TLS-фасад и HTTP, поэтому честная задержка у него выше.
	wsPenalty = 120
)

// latency отдаёт результат замера: >0 — миллисекунды, 0 — ещё не мерили,
// -1 — узел не ответил (тогда его нельзя выбирать автоматически).
func (a *App) latency(id string) int {
	a.latMu.Lock()
	defer a.latMu.Unlock()
	if a.lat == nil {
		return 0
	}
	return a.lat[id]
}

func (a *App) setLatency(id string, ms int) {
	a.latMu.Lock()
	if a.lat == nil {
		a.lat = map[string]int{}
	}
	a.lat[id] = ms
	a.latMu.Unlock()
}

// wsOnly сообщает, что до прямого порта узла ответа нет и замер снят через
// резервный транспорт VLESS+WS+TLS (порт 443 фасада).
func (a *App) wsOnly(id string) bool {
	a.latMu.Lock()
	defer a.latMu.Unlock()
	return a.ws[id]
}

func (a *App) setWsOnly(id string, v bool) {
	a.latMu.Lock()
	if a.ws == nil {
		a.ws = map[string]bool{}
	}
	if v {
		a.ws[id] = true
	} else {
		delete(a.ws, id)
	}
	a.latMu.Unlock()
}

// wsFront вытаскивает адрес TLS-фасада из резервной ссылки узла (vless+ws).
// Пустой результат — резервного транспорта у узла нет.
func wsFront(s Server) (string, int) {
	if s.VlessWS == nil {
		return "", 0
	}
	raw := strings.TrimSpace(*s.VlessWS)
	if !strings.HasPrefix(raw, "vless://") {
		return "", 0
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", 0
	}
	host := u.Hostname()
	if host == "" {
		return "", 0
	}
	port := 443
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			port = n
		}
	}
	return host, port
}

// pingOne меряет минимальное время TCP-соединения из pingAttempts попыток.
func pingOne(host string, port int) int {
	if host == "" || port <= 0 {
		return 0
	}
	addr := net.JoinHostPort(host, fmt.Sprint(port))
	best := 0
	for i := 0; i < pingAttempts; i++ {
		start := time.Now()
		conn, err := net.DialTimeout("tcp", addr, pingTimeout)
		if err != nil {
			continue
		}
		ms := int(time.Since(start).Milliseconds())
		conn.Close()
		if ms <= 0 {
			ms = 1
		}
		if best == 0 || ms < best {
			best = ms
		}
	}
	return best
}

// pingAll опрашивает все включённые узлы параллельно и обновляет список.
func (a *App) pingAll() {
	// В режиме TUN весь трафик уже идёт через узел: замер «до узла» в этот
	// момент показывает дорогу внутри туннеля и только портит картину.
	if a.connected && a.mode() == core.ModeTun {
		return
	}
	servers := append([]Server{}, a.servers...)
	if len(servers) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, s := range servers {
		if !s.Enabled {
			continue
		}
		wg.Add(1)
		go func(s Server) {
			defer wg.Done()
			ms := pingOne(s.Host, s.Port)
			viaWS := false
			if ms <= 0 {
				// Прямой порт молчит не всегда по вине узла: провайдер
				// пользователя может резать конкретный порт, а сам узел жив.
				// Тогда проверяем резервный вход (WS-фасад) и держим узел
				// доступным, но с надбавкой — прямой Reality всё равно лучше.
				if host, port := wsFront(s); port > 0 {
					if wms := pingOne(host, port); wms > 0 {
						ms = wms + wsPenalty
						viaWS = true
					}
				}
			}
			if ms <= 0 {
				ms = -1
			}
			a.setLatency(s.ID, ms)
			a.setWsOnly(s.ID, viaWS)
		}(s)
	}
	wg.Wait()
	a.ui(a.refreshServerModel)
}

// pingLoop — фоновая проверка: сразу после входа и затем каждые 20 минут.
func (a *App) pingLoop() {
	if a.quitting {
		return
	}
	a.pingAll()
	for {
		select {
		case <-a.pingStop:
			return
		case <-time.After(pingEvery):
			a.pingAll()
		}
	}
}

// nodeScore — оценка узла для автовыбора. Меньше — лучше.
// Сначала живые, затем по клиентской задержке (0 — неизвестна), затем по
// числу клиентов на узле, и лишь потом по серверной метрике.
func nodeScore(s Server, latency int) (int, int, int, int) {
	dead := 0
	if !s.Online {
		dead = 1
	}
	// Замер с нашей стороны важнее серверного: серверная цифра не знает,
	// что именно до этого узла у пользователя может не быть связи.
	lat := 0
	switch {
	case latency > 0:
		lat = latency
	case latency < 0:
		// Узел не ответил: он хуже любого живого, даже если сервер считает
		// его близким (бывает при закрытом порте или блокировке у провайдера).
		dead = 2
		lat = 9998
	case s.LatencyMS > 0:
		lat = s.LatencyMS
	default:
		lat = 9999
	}
	return dead, lat, s.Clients, s.LatencyMS
}

// bestNode возвращает лучший узел по задержке. Второе значение — false, если
// живых узлов с известной задержкой нет (тогда автовыбор не применяем).
func (a *App) bestNode() (Server, bool) {
	type cand struct {
		s     Server
		score [4]int
	}
	var list []cand
	for _, s := range a.servers {
		if !usableNode(s) {
			continue
		}
		d, lat, cl, srv := nodeScore(s, a.latency(s.ID))
		list = append(list, cand{s: s, score: [4]int{d, lat, cl, srv}})
	}
	if len(list) == 0 {
		return Server{}, false
	}
	sort.SliceStable(list, func(i, j int) bool {
		for k := 0; k < 4; k++ {
			if list[i].score[k] != list[j].score[k] {
				return list[i].score[k] < list[j].score[k]
			}
		}
		return false
	})
	// Узел без связи «лучшим» не считаем: иначе автовыбор увёл бы на узел,
	// до которого нет ответа, и подключение сорвалось бы из-за замера.
	if list[0].score[0] == 2 || list[0].score[1] >= 9998 {
		return list[0].s, false
	}
	return list[0].s, true
}

// serverByID — поиск узла в текущем списке.
func (a *App) serverByID(id string) (Server, bool) {
	for _, s := range a.servers {
		if s.ID == id {
			return s, true
		}
	}
	return Server{}, false
}

// usableNode — узел, на который эта программа действительно может подключиться.
// В списке с сервера есть и L2TP-узел («builtin») для ручной настройки — в
// программе он не используется, поэтому ни в списке, ни в автовыборе не нужен.
func usableNode(s Server) bool {
	if !s.Enabled || s.Port <= 0 {
		return false
	}
	return s.Kind == "" || s.Kind == "vless"
}

// latencyLabel — суффикс для списка серверов: « · 42 мс», « · —».
func (a *App) latencyLabel(s Server) string {
	ms := a.latency(s.ID)
	viaWS := a.wsOnly(s.ID)
	switch ms {
	case -1:
		return " · нет ответа"
	case 0:
		viaWS = false
		ms = s.LatencyMS
	}
	if ms <= 0 {
		ms = 0
	}
	if viaWS {
		// До прямого порта ответа нет — работает только резервный вход.
		if ms >= 1000 {
			return " · через WS"
		}
		return fmt.Sprintf(" · через WS · %d мс", ms-wsPenalty)
	}
	switch {
	case ms > 0 && ms < 1000:
		return fmt.Sprintf(" · %d мс", ms)
	case ms >= 1000:
		return " · >1 с"
	}
	if !s.Online {
		return " · недоступен"
	}
	return " · —"
}

// refreshServerModel перестраивает список серверов с задержками, сохраняя
// выбранный пункт. Вызывается после пинга и после загрузки конфига.
func (a *App) refreshServerModel() {
	if a.srvCombo == nil {
		return
	}
	model := []string{autoNodeLabel}
	ids := []string{""}
	for _, s := range a.servers {
		if !usableNode(s) {
			continue
		}
		model = append(model, s.Name+a.latencyLabel(s))
		ids = append(ids, s.ID)
	}
	a.srvMu.Lock()
	a.srvIDs = ids
	a.srvMu.Unlock()

	idx := 0
	sel := a.selectedNodeID()
	for i, id := range ids {
		if id != "" && id == sel {
			idx = i
			break
		}
	}
	a.srvUpdating = true
	_ = a.srvCombo.SetModel(model)
	if idx < len(model) {
		a.srvCombo.SetCurrentIndex(idx)
	}
	a.srvUpdating = false

	// Та же выдача — в карточку списка узлов (night.go).
	if a.nodeList != nil {
		rows := make([]NodeRow, 0, len(ids))
		for i, id := range ids {
			r := NodeRow{Name: strings.TrimSpace(model[i]), MS: -1, On: true}
			if id == "" {
				r.Name = "Smart Node"
				r.Sub = "лучший узел по задержке"
			} else if s, ok := a.serverByID(id); ok {
				r.Name = s.Name
				r.Sub = nodeSub(s)
				r.On = s.Online
				a.latMu.Lock()
				ms, has := a.lat[id]
				ws := a.ws[id]
				a.latMu.Unlock()
				if has {
					r.MS = ms
				}
				r.WS = ws
			}
			rows = append(rows, r)
		}
		a.nodeList.SetRows(rows, idx)
	}
}

// selectedNodeID — узел, выбранный пользователем; пусто — Smart Node.
func (a *App) selectedNodeID() string {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()
	return a.selNode
}

func (a *App) setSelectedNodeID(id string) {
	a.srvMu.Lock()
	a.selNode = id
	a.srvMu.Unlock()
}

// onServerChanged вызывается при выборе пункта в списке серверов.
// Пустой id — Smart Node: узел выбирается по задержке при подключении.
func (a *App) onServerChanged() {
	if a.srvUpdating || a.srvCombo == nil {
		return
	}
	i := a.srvCombo.CurrentIndex()
	a.srvMu.Lock()
	ids := append([]string{}, a.srvIDs...)
	a.srvMu.Unlock()
	if i < 0 || i >= len(ids) {
		return
	}
	a.applyNodeChoice(ids[i])
}

// pickNode — клик по строке списка узлов в интерфейсе «Ночной пульт».
func (a *App) pickNode(i int) {
	a.srvMu.Lock()
	ids := append([]string{}, a.srvIDs...)
	a.srvMu.Unlock()
	if i < 0 || i >= len(ids) {
		return
	}
	// Держим скрытый ComboBox в согласии со списком: он остаётся источником
	// выбора для остальной логики (onServerChanged, ensureNode, профиль).
	if a.srvCombo != nil {
		a.srvUpdating = true
		_ = a.srvCombo.SetCurrentIndex(i)
		a.srvUpdating = false
	}
	a.applyNodeChoice(ids[i])
}

// applyNodeChoice фиксирует выбранный узел (пустой id — Smart Node).
func (a *App) applyNodeChoice(id string) {
	a.setSelectedNodeID(id)
	if id == "" {
		if s, ok := a.bestNode(); ok {
			a.logf("Smart Node: выбран %s%s", s.Name, a.latencyLabel(s))
		} else {
			a.logf("Smart Node включён: узел выберется при подключении")
		}
	} else if s, ok := a.serverByID(id); ok {
		a.logf("Выбран узел %s%s", s.Name, a.latencyLabel(s))
	}
	// Выбор запоминаем в профиле: при следующем запуске он останется прежним.
	if a.session != nil {
		a.session.Node = id
		if a.session.Token != "" {
			_ = SaveSession(a.session)
		}
	}
	if a.connected {
		a.logf("Узел применится при следующем подключении")
	}
}

// ensureNode переключает аккаунт на нужный узел перед подключением.
// Smart Node (пустой выбор) берёт узел с наименьшей задержкой; если живых
// замеров нет — оставляем текущий ключ, чтобы не сорвать подключение.
func (a *App) ensureNode(ctx context.Context) error {
	if a.key == nil {
		return nil
	}
	target := a.selectedNodeID()
	if target == "" {
		s, ok := a.bestNode()
		if !ok {
			a.logf("Smart Node: надёжного узла нет, остаюсь на текущем")
			return nil
		}
		target = s.ID
		a.logf("Smart Node: %s%s", s.Name, a.latencyLabel(s))
	}
	if target == "" || target == a.key.Server || target == a.key.ServerName {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	a.logf("Переключаю узел…")
	if err := a.switchNode(target); err != nil {
		return fmt.Errorf("узел не переключился: %v", err)
	}
	a.ui(a.refreshServerModel)
	if a.key != nil && a.key.ServerName != "" {
		a.logf("Узел: %s", a.key.ServerName)
	}
	return nil
}

// nextNode — следующий по задержке узел, кроме текущего и уже отброшенных.
// Нужен, когда подключение через лучший узел не удалось: пробуем следующий,
// а не показываем ошибку сразу.
func (a *App) nextNode(except map[string]bool) (Server, bool) {
	var best Server
	found := false
	var bs [4]int
	for _, s := range a.servers {
		if !usableNode(s) || except[s.ID] {
			continue
		}
		d, lat, cl, srv := nodeScore(s, a.latency(s.ID))
		if d == 2 || lat >= 9998 {
			continue
		}
		sc := [4]int{d, lat, cl, srv}
		if !found || lessScore(sc, bs) {
			best, bs, found = s, sc, true
		}
	}
	return best, found
}

func lessScore(a, b [4]int) bool {
	for i := 0; i < 4; i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
