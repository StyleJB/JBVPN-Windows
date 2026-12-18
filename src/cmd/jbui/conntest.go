//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"jbvpn/win/internal/core"
)

// «Тест соединения» — порт экрана SpeedTest из Android-клиента.
//
// Что проверяем и зачем:
//  1. туннель — реально ли трафик выходит через узел (запрос по локальному
//     прокси ядра к контрольному адресу и сверка внешнего IP с выходом узла);
//  2. пинг — min/avg/max/джиттер и потери, 7 замеров по 1 байту;
//  3. скорость — скачивание и отдача через тот же туннель.
//
// Почему через прокси, а не «обычными сокетами», как в Android: там всегда
// поднят TUN и системные маршруты сами заворачивают пакеты. В Windows-клиенте
// режим прокси (по умолчанию) TUN не поднимает — обычный сокет ушёл бы мимо
// туннеля и замер показал бы скорость домашнего канала. Локальный mixed-порт
// ядра есть в обоих режимах, поэтому запросы через него честно идут через узел.
//
// IP в интерфейсе маскируется звёздочками (как в Android, IpMask): значение
// нужно только для сверки, показывать его незачем — уходит в скриншоты.

const (
	ctPingCount = 7
	ctDownLimit = 8 << 20 // 8 МиБ — как DOWN_LIMIT в SpeedTest.kt
	ctUpBytes   = 3 << 20 // 3 МиБ — как UP_BYTES
)

// ConnTest — состояние замера, уходит в окно событием "conntest".
type ConnTest struct {
	Running  bool    `json:"running"`
	Done     bool    `json:"done"`
	Phase    string  `json:"phase"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`

	Tunnel   bool   `json:"tunnel"`
	TunnelTx string `json:"tunnelText,omitempty"`
	NodeName string `json:"nodeName"`
	ExitIP   string `json:"exitIp"`
	NodeIP   string `json:"nodeIp"`
	CheckMs  int    `json:"checkMs"`

	PingOK   bool `json:"pingOk"`
	PingMin  int  `json:"pingMin"`
	PingAvg  int  `json:"pingAvg"`
	PingMax  int  `json:"pingMax"`
	Jitter   int  `json:"jitter"`
	LossPct  int  `json:"lossPct"`
	Sent     int  `json:"sent"`
	Received int  `json:"received"`

	DownBps int64   `json:"downBps"`
	UpBps   int64   `json:"upBps"`
	DownMB  float64 `json:"downMb"`
	UpMB    float64 `json:"upMb"`

	WithSpeed bool  `json:"withSpeed"`
	At        int64 `json:"at"`
}

type ctTarget struct {
	label string
	ping  string
	down  string
	up    string
}

var ctTargets = []ctTarget{
	// Основная точка — CDN с широким пирингом, обычно рядом с узлом.
	{
		label: "Cloudflare",
		ping:  "https://speed.cloudflare.com/__down?bytes=1",
		down:  fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", ctDownLimit),
		up:    "https://speed.cloudflare.com/__up",
	},
	// Запасная — свой сервер на вне-российском домене, если у узла нет
	// доступа к Cloudflare. Домены .ru намеренно не используем: узел Xray
	// отправляет .ru-трафик напрямую, и замер показал бы скорость провайдера.
	{
		label: "jbvpn.art",
		ping:  "https://jbvpn.art/speedtest/ping.txt",
		down:  "https://jbvpn.art/speedtest/10mb.bin",
		up:    "https://jbvpn.art/speedtest/up.php",
	},
	{
		label: "jbvpn.online",
		ping:  "https://jbvpn.online/speedtest/ping.txt",
		down:  "https://jbvpn.online/speedtest/10mb.bin",
		up:    "https://jbvpn.online/speedtest/up.php",
	},
}

// контрольные адреса «трафик вообще куда-то идёт» — только вне-российские
// домены, которые узел Xray не пускает напрямую (иначе проверка туннеля
// проходила бы через провайдера даже при мёртвом VPN).
var ctProbeURLs = []string{
	"https://www.gstatic.com/generate_204",
	"https://connectivitycheck.gstatic.com/generate_204",
	"https://cp.cloudflare.com/generate_204",
	"https://cloudflare.com/cdn-cgi/trace",
}

// выходы для определения внешнего IP (первый ответивший)
var ctIPURLs = []string{
	"https://api.ipify.org",
	"https://ifconfig.me/ip",
	"https://1.1.1.1/cdn-cgi/trace",
}

var (
	ctMu      sync.Mutex
	ctBusy    bool
	ctTargetI int
)

// RunConnTest запускает замер; прогресс приходит событиями "conntest".
func (a *App) RunConnTest(withSpeed bool) error {
	a.mu.Lock()
	connected := a.state.Connected
	nodeName := a.state.NodeName
	nodeID := a.state.NodeID
	a.mu.Unlock()

	if !connected {
		return errors.New("сначала подключитесь к серверу")
	}

	ctMu.Lock()
	if ctBusy {
		ctMu.Unlock()
		return errors.New("тест уже идёт")
	}
	ctBusy = true
	ctMu.Unlock()

	t := ConnTest{Running: true, WithSpeed: withSpeed, NodeName: nodeName, At: time.Now().Unix()}
	a.emitTest(t)

	go func() {
		defer func() {
			ctMu.Lock()
			ctBusy = false
			ctMu.Unlock()
		}()
		a.runConnTest(&t, nodeID, withSpeed)
	}()
	return nil
}

// ConnTestState отдаёт последний известный результат (окно перерисовалось —
// не потерять цифры).
func (a *App) ConnTestState() ConnTest {
	ctMu.Lock()
	defer ctMu.Unlock()
	return ctLast
}

var ctLast ConnTest

func (a *App) emitTest(t ConnTest) {
	t.At = time.Now().Unix()
	ctMu.Lock()
	ctLast = t
	ctMu.Unlock()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "conntest", t)
	}
}

func ctProxyURL() *url.URL {
	return &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", core.SBTestPort)}
}

func ctClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyURL(ctProxyURL()),
		DialContext: (&net.Dialer{
			Timeout:   timeout,
			KeepAlive: 5 * time.Second,
		}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DisableKeepAlives:     false,
		MaxIdleConnsPerHost:   4,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: tr, Timeout: timeout + 5*time.Second}
}

// ctGet делает GET через туннель и возвращает тело (ограниченное limit) и время
// до последнего прочитанного байта.
func ctGet(c *http.Client, rawURL string, limit int64) ([]byte, time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "JBVpn-win-conntest/1")

	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var buf bytes.Buffer
	if limit > 0 {
		_, err = io.Copy(&buf, io.LimitReader(resp.Body, limit))
	} else {
		_, err = io.Copy(&buf, io.LimitReader(resp.Body, 1<<20))
	}
	if err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), time.Since(start), nil
}

// ctTargetOrder — порядок перебора точек замера начиная с последней удачной.
func ctTargetOrder() []int {
	ctMu.Lock()
	start := ctTargetI
	ctMu.Unlock()
	out := make([]int, 0, len(ctTargets))
	for i := 0; i < len(ctTargets); i++ {
		out = append(out, (start+i)%len(ctTargets))
	}
	return out
}

func ctRemember(i int) {
	ctMu.Lock()
	ctTargetI = i
	ctMu.Unlock()
}

func (a *App) runConnTest(t *ConnTest, nodeID string, withSpeed bool) {
	// 1. Туннель жив?
	t.Running, t.Phase, t.Progress = true, "Проверяю, что трафик идёт через узел", 0.05
	a.emitTest(*t)

	// Если локальный порт ядра не слушается, дальше проверять нечего: любая
	// попытка «идти через туннель» упирается в закрытый порт. Пишем это прямо,
	// чтобы был виден уровень поломки (ядро / узел / выход в сеть).
	if !ctPortOpen(core.SBTestPort) {
		t.Running, t.Done = false, true
		t.Tunnel, t.PingOK = false, false
		t.LossPct = 100
		msg := fmt.Sprintf("ядро не запущено: локальный порт 127.0.0.1:%d не слушается", core.SBTestPort)
		// Заодно говорим, что с адаптером: отключённый адаптер — самая частая
		// причина, по которой TUN не стартует (Wintun не открывает его вовсе).
		name := tunIfaceName
		if a.engine != nil {
			if n := a.engine.tunIface(); n != "" {
				name = n
			}
		}
		if exists, enabled := tunAdapterInfo(name); exists {
			if enabled {
				msg += " (адаптер " + name + " есть, включён)"
			} else {
				msg += " (адаптер " + name + " есть, но ОТКЛЮЧЁН — режим VPN не поднимется)"
			}
		}
		t.TunnelTx = msg
		t.Phase = "Готово"
		t.Progress = 1
		a.emitTest(*t)
		return
	}

	pc := ctClient(8 * time.Second)
	tunnelOK := false
	var checkMs int
	var lastErr error
	for _, u := range ctProbeURLs {
		if _, d, err := ctGet(pc, u, 1024); err == nil {
			tunnelOK = true
			checkMs = int(d.Milliseconds())
			break
		} else {
			lastErr = err
		}
	}
	pc.CloseIdleConnections()

	if !tunnelOK {
		t.Running, t.Done = false, true
		t.Tunnel, t.PingOK = false, false
		t.LossPct = 100
		t.TunnelTx = "трафик не идёт через узел"
		if lastErr != nil {
			t.TunnelTx += ": " + ctShortErr(lastErr)
		}
		t.Phase = "Готово"
		t.Progress = 1
		a.emitTest(*t)
		return
	}

	// 2. Чей это выход? Сверяем с IP узла (логика — на настоящих адресах,
	//    маскировка только для показа).
	t.Phase, t.Progress = "Определяю выходной адрес", 0.12
	a.emitTest(*t)

	exitIP := ctExitIP(tunnelOK)
	t.Tunnel, t.TunnelTx, t.CheckMs, t.ExitIP = true, "трафик идёт через узел", checkMs, exitIP
	t.NodeIP = a.ctNodeIP(nodeID)
	if t.NodeIP != "" && exitIP != "" && t.NodeIP != exitIP {
		t.Tunnel = true
		t.TunnelTx = "трафик идёт через узел, но выходной адрес не совпал с адресом узла"
	}
	a.emitTest(*t)

	// 3. Пинг.
	t.Phase, t.Progress = "Замеряю задержку", 0.2
	a.emitTest(*t)
	a.runCtPing(t)

	// 4. Скорость.
	if withSpeed {
		a.runCtSpeed(t)
	}

	t.Running, t.Done = false, true
	t.Phase, t.Progress = "Готово", 1
	a.emitTest(*t)
}

// ctPortOpen — слушается ли локальный порт (быстрая проверка без сети).
func ctPortOpen(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 1500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ctShortErr делает текст ошибки пригодным для строки статуса.
func ctShortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s) > 90 {
		s = s[i+2:]
	}
	if len(s) > 140 {
		s = s[:140] + "…"
	}
	return s
}

func ctExitIP(tunnelOK bool) string {
	if !tunnelOK {
		return ""
	}
	c := ctClient(6 * time.Second)
	defer c.CloseIdleConnections()
	for _, u := range ctIPURLs {
		b, _, err := ctGet(c, u, 256)
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(b))
		if strings.Contains(s, "ip=") { // формат 1.1.1.1/cdn-cgi/trace
			for _, line := range strings.Split(s, "\n") {
				if strings.HasPrefix(line, "ip=") {
					s = strings.TrimPrefix(line, "ip=")
					break
				}
			}
		}
		fields := strings.Fields(s)
		if len(fields) > 0 && net.ParseIP(fields[0]) != nil {
			return fields[0]
		}
	}
	return ""
}

func (a *App) ctNodeIP(nodeID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range a.nodes {
		if n.ID == nodeID {
			// Сначала настоящий адрес узла из кабинета. DNS не трогаем, пока
			// он есть: под TUN домен резолвится через туннель и может дать
			// чужой адрес — тогда проверка ругалась на рабочем соединении.
			if ip := strings.TrimSpace(n.exitIP); ip != "" {
				return ip
			}
			host := strings.TrimSpace(n.Host)
			host = strings.Trim(host, "[]")
			if net.ParseIP(host) != nil {
				return host
			}
			// Домен: один раз резолвим, ошибку молча игнорируем.
			if ips, err := net.LookupIP(host); err == nil {
				for _, ip := range ips {
					if v4 := ip.To4(); v4 != nil {
						return v4.String()
					}
				}
			}
			return ""
		}
	}
	return ""
}

func (a *App) runCtPing(t *ConnTest) {
	type sample struct {
		ms int
		ok bool
	}
	var target ctTarget
	found := -1
	for _, i := range ctTargetOrder() {
		c := ctClient(6 * time.Second)
		_, _, err := ctGet(c, ctTargets[i].ping, 64)
		c.CloseIdleConnections()
		if err == nil {
			target, found = ctTargets[i], i
			break
		}
	}
	if found < 0 {
		t.PingOK = false
		t.LossPct = 100
		t.Sent = ctPingCount
		a.emitTest(*t)
		return
	}
	ctRemember(found)

	samples := make([]int, 0, ctPingCount)
	sent, recv := 0, 0
	c := ctClient(6 * time.Second)
	defer c.CloseIdleConnections()
	for i := 0; i <= ctPingCount; i++ { // первый запрос — «прогрев», в статистику не идёт
		u := fmt.Sprintf("%s%cn=%d&t=%d", target.ping,
			map[bool]byte{true: '&', false: '?'}[strings.Contains(target.ping, "?")],
			i, time.Now().UnixNano())
		start := time.Now()
		_, _, err := ctGet(c, u, 64)
		ms := int(time.Since(start).Milliseconds())
		if i > 0 {
			sent++
			if err == nil {
				recv++
				samples = append(samples, ms)
			}
		}
		t.Progress = 0.2 + 0.35*float64(i+1)/float64(ctPingCount+1)
		t.Phase = fmt.Sprintf("Замеряю задержку %d/%d", i, ctPingCount)
		t.Sent, t.Received = sent, recv
		t.LossPct = int(float64(sent-recv) * 100 / float64(imax(sent, 1)))
		if len(samples) > 0 {
			t.PingMin, t.PingMax = samples[0], samples[0]
			sum := 0
			for _, s := range samples {
				if s < t.PingMin {
					t.PingMin = s
				}
				if s > t.PingMax {
					t.PingMax = s
				}
				sum += s
			}
			t.PingAvg = sum / len(samples)
			if len(samples) > 1 {
				jt := 0
				for k := 1; k < len(samples); k++ {
					if d := samples[k] - samples[k-1]; d < 0 {
						jt += -d
					} else {
						jt += d
					}
				}
				t.Jitter = jt / (len(samples) - 1)
			}
			t.PingOK = recv > 0
		}
		a.emitTest(*t)
		time.Sleep(120 * time.Millisecond)
	}
	if len(samples) == 0 {
		t.PingOK = false
		t.LossPct = 100
	}
}

func (a *App) runCtSpeed(t *ConnTest) {
	// Скачивание.
	t.Phase, t.Progress = "Замеряю скорость скачивания", 0.56
	a.emitTest(*t)

	down := int64(0)
	var gotBytes int64
	for _, i := range ctTargetOrder() {
		c := ctClient(20 * time.Second)
		started := time.Now()
		lastEmit := time.Time{}
		n, bps, err := ctDownload(c, ctTargets[i].down, 15*time.Second, func(done int64) {
			// Профиль скорости: отдаём промежуточные значения не чаще ~4 раз в секунду,
			// чтобы график «Поток скорости» строился по реальным замерам, а не по одной точке.
			elapsed := time.Since(started).Seconds()
			if elapsed < 0.30 {
				return
			}
			if !lastEmit.IsZero() && time.Since(lastEmit) < 250*time.Millisecond {
				return
			}
			lastEmit = time.Now()
			t.DownBps = int64(float64(done) / elapsed)
			t.DownMB = float64(done) / (1 << 20)
			t.Progress = 0.56 + 0.14*float64(done)/float64(ctDownLimit)
			if t.Progress > 0.70 {
				t.Progress = 0.70
			}
			a.emitTest(*t)
		})
		c.CloseIdleConnections()
		if err == nil && bps > 0 {
			down, gotBytes = bps, n
			ctRemember(i)
			break
		}
		// Неудачная цель не должна оставлять в событии частичную скорость.
		t.DownBps, t.DownMB = 0, 0
	}
	if down > 0 {
		t.DownBps = down
		t.DownMB = float64(gotBytes) / (1 << 20)
	}
	t.Progress = 0.56 + 0.14*float64(gotBytes)/float64(ctDownLimit)
	if t.Progress > 0.70 {
		t.Progress = 0.70
	}
	a.emitTest(*t)

	// Отдача.
	t.Phase, t.Progress = "Замеряю скорость отдачи", 0.72
	a.emitTest(*t)

	up := int64(0)
	for _, i := range ctTargetOrder() {
		c := ctClient(25 * time.Second)
		bps, err := ctUpload(c, ctTargets[i].up, ctUpBytes)
		c.CloseIdleConnections()
		if err == nil && bps > 0 {
			up = bps
			ctRemember(i)
			break
		}
	}
	if up > 0 {
		t.UpBps = up
		t.UpMB = float64(ctUpBytes) / (1 << 20)
	}
	t.Phase, t.Progress = "Готово", 1
	a.emitTest(*t)
}

// ctDownload читает поток через туннель и считает байты/секунду; обрывает
// на ctDownLimit или по времени.
func ctDownload(c *http.Client, rawURL string, maxDur time.Duration, onProg func(int64)) (int64, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), maxDur+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "JBVpn-win-conntest/1")

	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		return 0, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var total int64
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		total += int64(n)
		if n > 0 && onProg != nil {
			onProg(total)
		}
		if total >= ctDownLimit || time.Since(start) > maxDur {
			break
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			break
		}
	}
	secs := time.Since(start).Seconds()
	if total <= 0 || secs <= 0 {
		return total, 0, errors.New("сервер не отдал данные")
	}
	return total, int64(float64(total) / secs), nil
}

// ctUpload постит ctUpBytes байт через туннель.
func ctUpload(c *http.Client, rawURL string, size int) (int64, error) {
	body := bytes.Repeat([]byte{0x5b}, size)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "JBVpn-win-conntest/1")

	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	secs := time.Since(start).Seconds()
	if secs <= 0.01 {
		return 0, errors.New("слишком быстрый ответ")
	}
	return int64(float64(size) / secs), nil
}

func imax(a, b int) int {
	if a > b {
		return a
	}
	return b
}
