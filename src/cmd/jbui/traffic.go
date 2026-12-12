//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"jbvpn/win/internal/core"
)

// Счётчик трафика.
//
// Цифры берём не из счётчиков адаптера: sing-box поднимает Clash-совместимый
// API на 127.0.0.1:19090 (порт слушает только петля, доступ по секрету). Там
// есть uploadTotal/downloadTotal — ровно то, что прошло через туннель за
// сессию. Так счётчики одинаково работают во всех трёх режимах, включая mixed,
// где трафик идёт и через адаптер, и через системный прокси.
var clashURL = fmt.Sprintf("http://127.0.0.1:%d/connections", core.ClashPort)

type clashStat struct {
	UploadTotal   int64             `json:"uploadTotal"`
	DownloadTotal int64             `json:"downloadTotal"`
	Connections   []json.RawMessage `json:"connections"`
}

// clashTotals отдаёт суммарные счётчики и число ЖИВЫХ соединений: по ним
// сторож понимает, идёт ли через ядро трафик вообще.
func clashTotals() (up, down int64, conns int, ok bool) {
	cl := &http.Client{Timeout: 2500 * time.Millisecond}
	req, err := http.NewRequest("GET", clashURL, nil)
	if err != nil {
		return 0, 0, 0, false
	}
	req.Header.Set("Authorization", "Bearer jbvpn")
	resp, err := cl.Do(req)
	if err != nil {
		return 0, 0, 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, 0, 0, false
	}
	var st clashStat
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return 0, 0, 0, false
	}
	return st.UploadTotal, st.DownloadTotal, len(st.Connections), true
}

// startTraffic запускает опрос ядра раз в секунду для НОВОЙ сессии. Прошлый
// цикл не «убивается» флагом, а закрывается каналом: так между «стоп» и
// «подключить заново» не остаётся окна, в котором старый цикл уже вышел, а
// новый не запустился (именно из-за этой гонки окно «Трафик сессии» один раз
// замирало: цифры и таймер застывали, пока не переподключишься вручную).
func (a *App) startTraffic() {
	a.mu.Lock()
	a.state.Upload = 0
	a.state.Download = 0
	a.state.UpSpeed = 0
	a.state.DownSpeed = 0
	a.state.SessionStart = time.Now().Unix()
	if a.trafficStop != nil {
		close(a.trafficStop)
	}
	stop := make(chan struct{})
	a.trafficStop = stop
	a.trafficGen++
	gen := a.trafficGen
	a.mu.Unlock()

	go a.trafficLoop(gen, stop)
}

func (a *App) trafficLoop(gen int, stop chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	lastAt := time.Now()
	lastUp, lastDown := int64(0), int64(0)
	// Счётчики ядра — не «за сессию», а «с момента старта sing-box». Ядро
	// перезапускается (сторож, смена стека TUN, обрыв), и тогда uploadTotal
	// начинается с нуля. Раньше из-за этого «Трафик сессии» прыгал назад или
	// вообще замирал на старом значении. Поэтому считаем СВОЮ сумму: держим
	// базу последнего замера и накапливаем только приращения, а при
	// уменьшении счётчика (перезапуск) просто переустанавливаем базу.
	seeded := false
	var sessUp, sessDown int64
	lastChange := time.Now()
	fails := 0
	starved := "" // уже предупредили о стороже, чтобы не писать в журнал каждую секунду

	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}

		a.mu.Lock()
		on := a.state.Connected
		cur := a.trafficGen
		a.mu.Unlock()
		if !on || cur != gen {
			return
		}

		up, down, conns, ok := clashTotals()
		now := time.Now()
		dt := now.Sub(lastAt).Seconds()
		if ok && (up != lastUp || down != lastDown) {
			lastChange = now
			starved = ""
		}

		a.mu.Lock()
		if ok {
			fails = 0
			if !seeded || up < lastUp || down < lastDown {
				// Первый замер сессии или ядро перезапустилось и обнулило
				// статистику: берём текущие значения за базу и ничего не
				// начисляем, иначе в счётчик попал бы «старый» трафик.
				seeded = true
				lastUp, lastDown, lastAt = up, down, now
			} else if dt > 0.2 {
				sessUp += up - lastUp
				sessDown += down - lastDown
				a.state.Upload = sessUp
				a.state.Download = sessDown
				// При простое — честный ноль, а не последнее значение.
				a.state.UpSpeed = perSec(up, lastUp, dt)
				a.state.DownSpeed = perSec(down, lastDown, dt)
				lastUp, lastDown, lastAt = up, down, now
			}
		} else {
			// Ядро не ответило (перезапуск/ещё не поднялось): скорости честно
			// нулевые, но состояние всё равно отправляем — таймер сессии в окне
			// не должен замирать из-за недоступной статистики.
			fails++
			a.state.UpSpeed = 0
			a.state.DownSpeed = 0
			// База сбрасывается: после ответа ядра счётчики могут быть уже
			// другими — пусть следующий удачный замер снова их засеет.
			seeded = false
		}
		a.mu.Unlock()

		if !ok && fails == 5 {
			coreLogf("traffic: Clash API %s не отвечает — счётчик трафика ждёт ядро", clashURL)
		}

		// Сторож ядра. Ядро «зависло», если:
		//  • Clash API молчит дольше apiFailLimit секунд (сессии в статистике
		//    нет, а окно продолжает показывать «подключено»), либо
		//  • счётчики замерли на frozenLimit при ЖИВЫХ соединениях. Долгий
		//    простой выглядит так же, поэтому перед перезапуском проверяем
		//    туннель запросом через прокси ядра: если он жив — это простой,
		//    а не обрыв, и перезапуск не нужен.
		reason := ""
		if !ok && fails >= apiFailLimit {
			// При нескольких параллельных скачиваниях Clash API может
			// подтормаживать, хотя ядро и туннель живы. Даём процессу шанс:
			// пока sing-box/xray запущены, не убиваем туннель с первого
			// длинного таймаута. Жёсткий перезапуск — только если API молчит
			// вдвое дольше лимита.
			if coresAlive() && fails < apiFailLimit*2 {
				// ждём: ядро работает, статистика временно недоступна
			} else {
				reason = fmt.Sprintf("нет ответа от ядра %d с", fails)
			}
		}
		if ok && conns > 0 && now.Sub(lastChange) >= frozenLimit {
			if perr := probeTunnelNode(8 * time.Second); perr != nil {
				reason = fmt.Sprintf("нет трафика %d с при %d соединениях (%v)",
					int(frozenLimit.Seconds()), conns, perr)
			} else {
				lastChange = now // туннель жив, просто нет нагрузки
			}
		}
		if reason != "" {
			if reason != starved {
				starved = reason
				coreLogf("watchdog: %s", reason)
			}
			if a.restartCore(reason) {
				return
			}
		}
		a.pushState()
	}
}

func (a *App) generation() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.trafficGen
}

func perSec(cur, prev int64, dt float64) int64 {
	d := float64(cur-prev) / dt
	if d < 0 || dt <= 0 {
		return 0
	}
	return int64(d)
}

// stopTraffic обнуляет счётчики сессии: окно «Трафик сессии» и график скорости
// не должны показывать цифры прошлого сеанса.
func (a *App) stopTraffic() {
	a.mu.Lock()
	a.trafficGen++
	if a.trafficStop != nil {
		close(a.trafficStop)
		a.trafficStop = nil
	}
	a.state.Upload = 0
	a.state.Download = 0
	a.state.UpSpeed = 0
	a.state.DownSpeed = 0
	a.state.SessionStart = 0
	a.mu.Unlock()
}

// coreLogf пишет строку клиента в общий журнал sb-ui.log — рядом с выводом ядер.
func coreLogf(format string, args ...any) {
	f, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] клиент: "+format+"\n",
		append([]any{time.Now().Format("15:04:05")}, args...)...)
}

// rotateLogIfNeeded не даёт журналу разрастаться до десятков мегабайт:
// большой файл дольше открывается и активнее сканируется антивирусом.
func rotateLogIfNeeded() {
	const limit = 8 << 20 // 8 МБ
	p := logPath()
	st, err := os.Stat(p)
	if err != nil || st.Size() < limit {
		return
	}
	old := p + ".old"
	_ = os.Remove(old)
	if err := os.Rename(p, old); err != nil {
		return
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
	}
}

func mbits(bps int64) string {
	return fmt.Sprintf("%.1f", float64(bps)*8/1e6)
}

// Сторож ядра: не больше restartMax перезапусков за restartWindow, а когда
// лимит исчерпан — редкий повтор раз в restartSlow, а не «сдался навсегда».
// Перезапуск идёт «изнутри» сессии: гасим ядро, снимаем флаг «подключено» и
// поднимаем соединение заново — счётчики сессии при этом начинаются с нуля.
const (
	apiFailLimit  = 12               // 12 с молчания API; при живом ядре — до 24 с
	frozenLimit   = 30 * time.Second // было 10 минут: столько ждём «замёрзший» трафик
	restartWindow = 15 * time.Minute
	restartMax    = 4
	restartSlow   = 2 * time.Minute
)

func (a *App) restartCore(reason string) bool {
	a.mu.Lock()
	if !a.state.Connected || a.state.Connecting {
		a.mu.Unlock()
		return false
	}
	cut := time.Now().Add(-restartWindow)
	keep := a.restarts[:0]
	for _, t := range a.restarts {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	a.restarts = keep
	if len(a.restarts) >= restartMax {
		last := a.restarts[len(a.restarts)-1]
		if time.Since(last) < restartSlow {
			a.mu.Unlock()
			return false
		}
		// Лимит исчерпан, но с последней попытки прошло много времени:
		// разрешаем ещё одну, оставляя только последнюю отметку.
		a.restarts = a.restarts[len(a.restarts)-1:]
	}
	a.restarts = append(a.restarts, time.Now())
	seq := a.stopSeq
	a.state.Connected = false
	a.state.Connecting = true
	a.state.LastError = "Ядро перезапущено автоматически: " + reason
	a.mu.Unlock()
	a.pushState()
	a.traySet(trayWait, "")
	coreLogf("watchdog: %s — перезапускаю ядро", reason)

	go func() {
		a.engine.stop()
		a.stopTraffic()
		time.Sleep(700 * time.Millisecond)
		// За паузу человек мог нажать «Отключить» — тогда не воскрешаем туннель.
		a.mu.Lock()
		cancelled := a.stopSeq != seq || !a.state.Connecting
		a.mu.Unlock()
		if cancelled {
			return
		}
		if err := a.connectGuarded(seq); err != nil {
			coreLogf("watchdog: перезапуск не удался: %v", err)
			a.mu.Lock()
			a.state.Connecting = false
			a.state.LastError = "Не удалось перезапустить ядро: " + err.Error()
			a.mu.Unlock()
			a.pushState()
			a.traySet(trayOff, "")
			return
		}
		coreLogf("watchdog: ядро перезапущено")
	}()
	return true
}
