package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// watchResult — итог наблюдения за основным процессом.
type watchResult struct {
	Lived  time.Duration
	Code   int32
	Exited bool   // true — процесс завершился; false — прожил весь лимит
	Err    string // ошибка запуска, если процесс не удалось стартовать
}

// watchRun запускает JBVPN.exe «под наблюдением» и, когда процесс исчезает,
// сообщает главное для разбора «открылось и сразу закрылось»: сколько секунд
// он прожил и с каким кодом завершился. Код 2 — паника Go, 0xC0000005 —
// нарушение доступа, 0xC0000409 — fast fail, 0xFFFFFFFF — убит извне.
func watchRun(dir string, w io.Writer, limit time.Duration) watchResult {
	exe := filepath.Join(dir, "JBVPN.exe")
	fmt.Fprintf(w, "\n=== ЗАПУСК ПОД НАБЛЮДЕНИЕМ ===\n")
	if _, err := os.Stat(exe); err != nil {
		fmt.Fprintf(w, "Не найден %s — положите этот файл рядом с JBVPN.exe.\n", exe)
		return watchResult{Err: err.Error()}
	}

	cmd := exec.Command(exe)
	cmd.Dir = dir
	// Главное для разбора паники: у GUI-программы нет своей консоли, и Go
	// пишет стек паники в никуда. Передаём ей СВОИ потоки вывода и требуем
	// полный стек — тогда причина видна прямо здесь, в этом окне.
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.Env = append(os.Environ(), "GOTRACEBACK=all")
	started := time.Now()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(w, "Не удалось запустить: %v\n", err)
		return watchResult{Err: err.Error()}
	}
	fmt.Fprintf(w, "Запущен: %s (PID %d)\n", exe, cmd.Process.Pid)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		lived := time.Since(started)
		code := exitCode(cmd, err)
		fmt.Fprintf(w, ">>> Программа завершилась через %.1f с. Код выхода: %d (0x%X) — %s\n",
			lived.Seconds(), code, uint32(code), describeExit(code))
		if lived < 30*time.Second {
			fmt.Fprintln(w, ">>> Это и есть «открылось и сразу закрылось»: процесс умер сам, а не был закрыт вами.")
		}
		return watchResult{Lived: lived, Code: code, Exited: true}
	case <-time.After(limit):
		lived := time.Since(started)
		fmt.Fprintf(w, ">>> Программа работает уже %.0f с и не закрывается — при запуске вручную сбоя нет.\n", lived.Seconds())
		fmt.Fprintln(w, ">>> Значит окно сворачивается в трей: посмотрите значок в трее (стрелка ^ возле часов).")
		return watchResult{Lived: lived, Exited: false}
	}
}

// exitCode достаёт код завершения процесса в виде int32.
func exitCode(cmd *exec.Cmd, waitErr error) int32 {
	if cmd.ProcessState == nil {
		if waitErr != nil {
			return -1
		}
		return 0
	}
	return int32(cmd.ProcessState.ExitCode())
}

// describeExit переводит код завершения в понятную фразу.
func describeExit(code int32) string {
	switch uint32(code) {
	case 0:
		return "штатное завершение: окно закрылось само или его закрыли"
	case 2:
		return "аварийное завершение Go (паника или fatal error)"
	case 1:
		return "общая ошибка запуска (1)"
	case 0xC0000005:
		return "нарушение доступа к памяти (access violation)"
	case 0xC0000409:
		return "fast fail: сработала защита стека/кучи"
	case 0xC0000135:
		return "не найдена нужная DLL"
	case 0xC0000142:
		return "сбой инициализации DLL"
	case 0xC000013A:
		return "процесс прерван (Ctrl+C / закрытие консоли)"
	case 0xC000001D:
		return "недопустимая инструкция процессора"
	case 0xC00000FD:
		return "переполнение стека"
	case 0xFFFFFFFF:
		return "процесс убит извне — антивирус, диспетчер задач или политика"
	}
	if code < 0 {
		return "процесс убит извне (антивирус/диспетчер задач) или аварийно завершён"
	}
	return "нестандартный код завершения"
}
