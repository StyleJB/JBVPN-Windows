package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"jbvpn/win/internal/core"
)

// Core — обёртка над процессом Xray-core.
type Core struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	logf    func(string)
	exe     string
	cfgPath string
	running bool
	ready   bool
	errLine string // последняя строка ошибки ядра — чтобы показать её пользователю
	onStop  func(string)
	// stopping — процесс гасим мы сами (отключение, смена транспорта, отмена).
	// В этом случае onStop вызывать нельзя: иначе «Отключить» показывал бы
	// «соединение прервано» и запускал автопереподключение.
	stopping bool
	// done закрывается, когда процесс ядра действительно завершился.
	// Без этого Stop() убивал процесс и сразу шёл дальше, а Wintun ещё
	// несколько секунд держал адаптер JBVPN — следующая попытка падала
	// с «Cannot create a file when that file already exists».
	done chan struct{}
}

func NewCore(logf func(string)) *Core {
	return &Core{logf: logf}
}

func (c *Core) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// SetOnStop задаёт обработчик аварийной остановки ядра после подключения:
// без него окно продолжало показывать «Подключено», хотя туннеля уже нет.
func (c *Core) SetOnStop(f func(string)) {
	c.mu.Lock()
	c.onStop = f
	c.mu.Unlock()
}

func (c *Core) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready
}

// Version возвращает первую строку вывода «xray version» — для журнала:
// при разборе проблем важно знать, какая сборка ядра у пользователя.
func (c *Core) Version(exe string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "version")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text == "" {
		if err != nil {
			return "нет ответа: " + err.Error()
		}
		return "нет ответа"
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	return text
}

// Check валидирует конфиг ядром (xray run -test) и возвращает текст ошибки.
func (c *Core) Check(exe, cfgPath string) error {
	return c.CheckCtx(context.Background(), exe, cfgPath)
}

// CheckCtx — Check с возможностью прервать проверку («Отменить»).
func (c *Core) CheckCtx(parent context.Context, exe, cfgPath string) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "run", "-test", "-c", cfgPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// CheckSingBoxCtx проверяет конфиг sing-box: у него своя подкоманда check.
func (c *Core) CheckSingBoxCtx(parent context.Context, exe, cfgPath string) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "check", "-c", cfgPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (c *Core) Start(exe, cfgPath, mode string) error {
	return c.StartCtx(context.Background(), exe, cfgPath, mode)
}

// StartCtx — запуск ядра, который можно прервать: ожидание готовности
// выходит сразу, как только пользователь нажал «Отменить», и глушит процесс.
func (c *Core) StartCtx(ctx context.Context, exe, cfgPath, mode string) error {
	port := SocksPortFor(mode)
	return c.StartPortCtx(ctx, exe, cfgPath, port)
}

// SocksPortFor — порт локального входа, по которому определяется готовность.
func SocksPortFor(mode string) int {
	if mode == "proxy" {
		return core.ProxyPort
	}
	return core.SocksPort
}

// StartPortCtx запускает ядро и ждёт, пока откроется локальный порт readyPort.
func (c *Core) StartPortCtx(ctx context.Context, exe, cfgPath string, readyPort int) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return fmt.Errorf("ядро уже запущено")
	}
	c.mu.Unlock()

	cmd := exec.Command(exe, "run", "-c", cfgPath)
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("не удалось запустить ядро: %w", err)
	}

	done := make(chan struct{})
	c.mu.Lock()
	c.cmd = cmd
	c.running = true
	c.ready = false
	c.exe = exe
	c.cfgPath = cfgPath
	c.errLine = ""
	c.stopping = false
	c.done = done
	c.mu.Unlock()

	go c.pump(stdout)
	go c.pump(stderr)

	go func() {
		_ = cmd.Wait()
		close(done)
		c.mu.Lock()
		wasReady := c.ready && !c.stopping
		c.running = false
		c.ready = false
		c.cmd = nil
		c.mu.Unlock()
		if wasReady {
			msg := c.takeErrLine()
			if msg == "" {
				msg = "ядро завершилось"
			}
			c.logf("Ядро остановлено: " + msg)
			c.mu.Lock()
			f := c.onStop
			c.mu.Unlock()
			if f != nil {
				f(msg)
			}
		}
	}()

	// Готовность определяем по реальному признаку, а не по «процесс пожил».
	// TUN поднимается медленно: wintun создаёт адаптер и ждёт устройство до
	// 15 секунд. Если считать готовностью «полторы секунды без ошибок»,
	// программа объявляет туннель поднятым, а через 15 секунд ядро падает
	// с 0xC0000035 — именно так выглядел запуск 1.6.1 в 14:12.
	// Признаки успеха: строка «started» в журнале ядра либо открывшийся
	// локальный SOCKS (он есть и в режиме TUN).
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			_ = c.stopQuiet()
			return err
		}
		if !c.Running() {
			if msg := c.takeErrLine(); msg != "" {
				return fmt.Errorf("ядро завершилось сразу после запуска: %s", msg)
			}
			return fmt.Errorf("ядро завершилось сразу после запуска")
		}
		if msg := c.peekErrLine(); msg != "" {
			_ = c.stopQuiet()
			return fmt.Errorf("%s", msg)
		}
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", readyPort), 300*time.Millisecond); err == nil {
			_ = conn.Close()
			// Порт открылся — но если ядро уже написало ошибку, верить нельзя.
			if msg := c.peekErrLine(); msg != "" {
				_ = c.stopQuiet()
				return fmt.Errorf("%s", msg)
			}
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	_ = c.stopQuiet()
	if msg := c.takeErrLine(); msg != "" {
		return fmt.Errorf("ядро не запустилось: %s", msg)
	}
	return fmt.Errorf("ядро не запустилось за 30 секунд")
}

// peekErrLine возвращает последнюю ошибку ядра, не очищая её.
func (c *Core) peekErrLine() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.errLine
}

func (c *Core) takeErrLine() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.errLine
	c.errLine = ""
	return m
}

func (c *Core) stopQuiet() error {
	c.mu.Lock()
	cmd := c.cmd
	done := c.done
	c.stopping = true
	c.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	_ = cmd.Process.Kill()
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

func (c *Core) pump(r io.ReadCloser) {
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.Contains(line, "started") || strings.Contains(line, "Xray") && strings.Contains(line, "started") {
			c.mu.Lock()
			c.ready = true
			c.mu.Unlock()
		}
		if looksLikeCoreFailure(line) {
			c.mu.Lock()
			c.errLine = line
			c.mu.Unlock()
		}
		if noisyCoreLine(line) {
			continue
		}
		c.logf(line)
	}
}

// noisyCoreLine / (ниже) — тонкие обёртки над internal/core: там же они
// покрыты тестами (core.LogNoise/core.LookFailure на реальных строках ядра).
func noisyCoreLine(line string) bool { return core.LogNoise(line) }

// looksLikeCoreFailure — строки, из-за которых ядро не поднимется:
// отказ слушать порт, отказ создать TUN, ошибка конфигурации.
func looksLikeCoreFailure(line string) bool { return core.LookFailure(line) }

func (c *Core) Stop() {
	c.mu.Lock()
	cmd := c.cmd
	done := c.done
	c.stopping = true
	c.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	// Ждём фактического выхода процесса: Wintun отпускает устройство только
	// тогда, когда процесс умер. Иначе следующий запуск получает
	// «файл уже существует» и тратит на это 15 секунд.
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	_ = os.Remove(filepath.Join(appDir(), "core.lock"))
}
