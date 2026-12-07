package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"jbvpn/win/internal/core"
)

// Traffic — счётчик трафика сессии. Данные берём у самого ядра
// (Statistics API на 127.0.0.1:10085): так счётчик честно показывает
// то, что реально прошло через туннель, и одинаково работает в режимах
// TUN и «прокси» — без опроса интерфейсов Windows и без прав администратора.
type Traffic struct {
	mu       sync.Mutex
	exe      string
	stopCh   chan struct{}
	doneCh   chan struct{}
	down     uint64
	up       uint64
	lastDown uint64
	lastUp   uint64
	lastAt   time.Time
	speedDn  float64
	speedUp  float64
	known    bool
	errs     int
}

func NewTraffic() *Traffic { return &Traffic{} }

// Snapshot отдаёт накопленные байты и текущую скорость (байт/с).
func (t *Traffic) Snapshot() (down, up uint64, speedDn, speedUp float64, known bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.down, t.up, t.speedDn, t.speedUp, t.known
}

// Start запускает опрос ядра раз в 2 секунды.
func (t *Traffic) Start(exe string) {
	t.Stop()
	t.mu.Lock()
	t.exe = exe
	t.down, t.up, t.lastDown, t.lastUp = 0, 0, 0, 0
	t.speedDn, t.speedUp = 0, 0
	t.known = false
	t.errs = 0
	t.lastAt = time.Now()
	t.stopCh = make(chan struct{})
	t.doneCh = make(chan struct{})
	stop, done := t.stopCh, t.doneCh
	t.mu.Unlock()

	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		tk := time.NewTicker(2 * time.Second)
		defer tk.Stop()
		for {
			t.poll()
			select {
			case <-stop:
				return
			case <-tk.C:
			}
		}
	}()
}

// Stop останавливает опрос. Данные последней сессии остаются в снимке,
// пока их не сбросит следующий Start.
func (t *Traffic) Stop() {
	t.mu.Lock()
	stop, done := t.stopCh, t.doneCh
	t.stopCh, t.doneCh = nil, nil
	t.mu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

type statsResp struct {
	Stat []struct {
		Name  string `json:"name"`
		Value any    `json:"value"`
	} `json:"stat"`
}

func (t *Traffic) poll() {
	t.mu.Lock()
	exe := t.exe
	t.mu.Unlock()
	if exe == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "api", "statsquery",
		"-server", fmt.Sprintf("127.0.0.1:%d", core.StatsPort), "-pattern", "inbound>>>")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		t.fail()
		return
	}
	var r statsResp
	if err := json.Unmarshal(out, &r); err != nil {
		t.fail()
		return
	}
	var dn, up uint64
	for _, s := range r.Stat {
		if strings.HasPrefix(s.Name, "inbound>>>api>>>") {
			continue
		}
		switch {
		case strings.HasSuffix(s.Name, ">>>traffic>>>downlink"):
			dn += toUint(s.Value)
		case strings.HasSuffix(s.Name, ">>>traffic>>>uplink"):
			up += toUint(s.Value)
		}
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lastAt.IsZero() {
		t.lastAt = now
	}
	dt := now.Sub(t.lastAt).Seconds()
	if dt > 0.2 {
		t.speedDn = float64(dn-t.lastDown) / dt
		t.speedUp = float64(up-t.lastUp) / dt
		if dn < t.lastDown || up < t.lastUp {
			// счётчики ядра сбросились (перезапуск) — начинаем заново
			t.speedDn, t.speedUp = 0, 0
		}
		t.lastAt = now
	}
	t.down, t.up = dn, up
	t.lastDown, t.lastUp = dn, up
	t.known = true
	t.errs = 0
}

func (t *Traffic) fail() {
	t.mu.Lock()
	t.errs++
	// Ядро могло ещё не поднять API сразу после старта — не пугаем
	// пользователя, просто ждём следующий опрос.
	if t.errs >= 3 {
		t.speedDn, t.speedUp = 0, 0
	}
	t.mu.Unlock()
}

func toUint(v any) uint64 {
	switch x := v.(type) {
	case float64:
		if x < 0 {
			return 0
		}
		return uint64(x)
	case string:
		n, _ := strconv.ParseUint(x, 10, 64)
		return n
	}
	return 0
}

// humanBytes — «12,3 МБ».
func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d Б", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	val := float64(n) / float64(div)
	return fmt.Sprintf("%.1f %sБ", val, []string{"К", "М", "Г", "Т"}[exp])
}

// humanSpeed — «1,2 Мбит/с» (скорость принято показывать в битах).
func humanSpeed(bps float64) string {
	if bps < 0 {
		bps = 0
	}
	bits := bps * 8
	switch {
	case bits < 1000:
		return fmt.Sprintf("%.0f бит/с", bits)
	case bits < 1000*1000:
		return fmt.Sprintf("%.1f Кбит/с", bits/1000)
	case bits < 1000*1000*1000:
		return fmt.Sprintf("%.1f Мбит/с", bits/1e6)
	default:
		return fmt.Sprintf("%.2f Гбит/с", bits/1e9)
	}
}
