package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/lxn/walk"

	"jbvpn/win/internal/precheck"
)

// forceConsole задаётся при сборке диагностического варианта:
// go build -ldflags "-X main.forceConsole=1" (подсистема консольная).
// Тогда окно консоли есть всегда, журнал дублируется на экран, а в конце
// программа ждёт Enter — текст ошибки не успевает исчезнуть.
var forceConsole = "0"

func main() {
	// Консоль по флагу --console: при «открывается и сразу закрывается»
	// запуск с ярлыка с этим параметром показывает текст ошибки на экране.
	console := false
	if forceConsole == "1" {
		console = true
		defer pauseConsole()
	}
	for _, arg := range os.Args[1:] {
		if arg == "--console" || arg == "-console" {
			console = attachConsole()
		}
	}

	// Лог пишем в %LOCALAPPDATA%\JBVPN, а если туда нельзя (политики,
	// контролируемые папки, антивирус) — в папку программы или во временную:
	// факт запуска и причина всегда остаются на диске.
	f, logPath := openLogFile()
	var sinks []io.Writer
	if f != nil {
		rw := &rotWriter{f: f, path: logPath}
		if st, err := f.Stat(); err == nil {
			rw.size = st.Size()
		}
		defer rw.Close()
		sinks = append(sinks, rw)
	}
	if console {
		sinks = append(sinks, os.Stdout)
	}
	if len(sinks) > 0 {
		log.SetOutput(io.MultiWriter(sinks...))
	}
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	debug.SetTraceback("all")
	startedAt := time.Now()

	defer func() {
		if r := recover(); r != nil {
			msg := time.Now().Format(time.RFC3339) + " panic in main: " + sprint(r) + "\n" + string(debug.Stack())
			log.Print(msg)
			writeCrash(appDir(), msg)
			fatalBox("Программа остановлена из-за внутренней ошибки.\n\n" +
				"Лог: " + logPath + "\ncrash.log — рядом с ним.")
		}
	}()

	// Баннер сразу: если программа закроется, в app.log видно, на каком шаге.
	log.Printf("=== JB VPN %s: старт (arch=%s, windows=%s — %s, прокси-режим=%v, elevated=%v)",
		appVersion, runtime.GOARCH, osVersion(), winName(), legacyWindows(), isElevated())
	log.Printf("exe=%q dir=%q", exePath(), exeDir())
	log.Printf("файлы: app.ico=%v ядро=%q", fileExists(filepath.Join(exeDir(), "app.ico")), findCore())
	if legacyWindows() {
		log.Printf("система старше Windows 10: TUN недоступен, используется прокси-режим (ядро xray7.exe)")
	}
	if win7WithoutSP1() {
		log.Printf("ВНИМАНИЕ: Windows 7 без Service Pack 1 — программа может не запуститься")
	}
	log.Printf("каталог данных: %q журнал: %q", appDir(), logPath)

	var (
		minimized   = flag.Bool("minimized", false, "запуск свёрнутым в трей")
		autoConnect = flag.Bool("connect", false, "сразу подключиться после запуска")
		safeMode    = flag.Bool("safe", false, "безопасный запуск: без трея, сессии и фоновых задач")
		diagMode    = flag.Bool("diag", false, "собрать диагностику в файл и выйти")
		// --console обрабатывается до flag.Parse (нужен ещё до журнала),
		// поэтому здесь он только объявлен, чтобы парсер не ругался и не
		// завершал процесс с кодом 2 «flag provided but not defined».
		consoleArg = flag.Bool("console", console, "показать окно консоли с журналом")
	)
	flag.Parse()
	log.Printf("параметры: minimized=%v connect=%v safe=%v diag=%v console=%v",
		*minimized, *autoConnect, *safeMode, *diagMode, *consoleArg)

	if *diagMode {
		out, err := writeDiagFile()
		if err != nil {
			log.Printf("не удалось записать diag.txt: %v", err)
			fatalBox("Не удалось записать файл диагностики.\n\n" + err.Error())
			return
		}
		log.Printf("диагностика записана: %s", out)
		openInExplorer(out)
		fatalBox("Диагностика сохранена:\n\n" + out +
			"\n\nПришлите этот файл — по нему видно, чего не хватает для запуска.")
		return
	}

	// Метка «скачано из интернета» ломает запуск JBVPN-Check.exe и мешает
	// ядрам: снимаем её со своих файлов, пока Windows не спросила пароль.
	if n := unblockOwnFiles(); n > 0 {
		log.Printf("снята метка «скачано из интернета» с файлов: %d", n)
	}

	// Предстартовая проверка: лучше сказать «нет xray.exe», чем молча
	// открыть окно, которое не сможет подключиться.
	if problems := preflight(); len(problems) > 0 && !*safeMode {
		log.Printf("предупреждения предпроверки: %d", len(problems))
	}

	if !singleInstance() {
		// Пометка занята — но это ещё не значит, что программа работает:
		// мьютекс мог остаться от прошлого запуска (снятая задача, сбой,
		// жёсткое завершение). Пока проверка верила только мьютексу, такой
		// след запирал программу до перезагрузки. Сверяемся со списком
		// процессов: копий нет — продолжаем запуск, пометка не помеха.
		if none, known := precheck.NoRunningCopies(); known && none {
			log.Printf("пометка единственного экземпляра осталась от прошлого запуска — продолжаю")
		} else {
			// Уже запущено: просим существующее окно показаться. Если работающая
			// копия лежит в другой папке (portable рядом с установленной), второй
			// запуск молча выходит — говорим об этом прямо, с путями.
			log.Printf("найден уже запущенный экземпляр — отправляю сигнал показа")
			if other := precheck.OtherCopyDir(exeDir()); other != "" {
				log.Printf("работает копия из другой папки: %q (наша: %q)", other, exeDir())
				fatalBox("JB VPN уже запущен из другой папки:\n\n" + other +
					"\n\nЭта копия (" + exeDir() + ") сейчас закроется, чтобы не мешать.\n\n" +
					"Совет: оставьте одну версию — удалите лишнюю папку или завершите " +
					"JBVPN.exe в «Диспетчере задач» (Ctrl+Shift+Esc) и запустите нужную.")
			}
			if notifyExistingInstance() {
				if !waitShowAck(2500 * time.Millisecond) {
					log.Printf("запущенный экземпляр не подтвердил показ окна")
					fatalBox("JB VPN уже запущен, но окно не отвечает.\n\n" +
						"Откройте «Диспетчер задач» (Ctrl+Shift+Esc), завершите процесс JBVPN.exe и запустите программу снова.\n\n" +
						"Лог: " + logPath)
				}
			} else {
				log.Printf("не удалось открыть событие показа — вероятно, экземпляр завис")
				fatalBox("JB VPN уже запущен (значок рядом с часами).\n\n" +
					"Если окно не появляется — завершите процесс JBVPN.exe в «Диспетчере задач» и запустите снова.\n\n" +
					"Лог: " + logPath)
			}
			return
		}
	}
	log.Printf("проверка единственного экземпляра пройдена")
	// Прошлый запуск мог завершиться аварийно в режиме «Прокси»: настройка
	// Windows осталась включённой на 127.0.0.1:10808, а ядра нет — без этой
	// чистки у пользователя не открывается ни один сайт.
	if clearStaleSystemProxy() {
		log.Printf("снят системный прокси, оставшийся от прошлого запуска")
	}
	// Остатки раздельного туннеля: sing-box, оставшийся от аварийного
	// завершения, держит адаптер JBVPN и перехватывает DNS, но без Xray
	// ничего не резолвит. Без этой чистки до первого «Подключить» у человека
	// нет интернета, а сама программа не может достучаться до сервера.
	if !*safeMode && cleanStaleTun() {
		log.Printf("сняты остатки раздельного туннеля прошлого запуска (ядра и адаптер JBVPN)")
	}
	// Дальше начинает работать оконная часть: текст паники из фоновых горутин
	// должен попадать в crash.log, а не исчезать вместе с процессом.
	redirectStderr()

	// Масштаб интерфейса под DPI и размер экрана — до создания окна.
	initUI()
	a := NewApp()
	a.autoConnect = *autoConnect
	a.safeMode = *safeMode
	if *safeMode {
		log.Printf("безопасный режим: трей, сессия и фоновые задачи отключены")
	}
	if err := a.Build(); err != nil {
		log.Printf("не удалось создать окно: %v", err)
		fatalBox("Не удалось создать окно программы.\n\n" + err.Error() +
			"\n\nПодробности: " + logPath)
		a.crashLog("Build: " + err.Error())
		return
	}
	log.Printf("окно создано")

	watchShowEvent(func() { a.ui(a.showWindow) })

	// Восстановление сессии.
	if previewActive() {
		a.previewFill()
	} else if !*safeMode && a.session != nil && a.session.Token != "" {
		a.api.Token = a.session.Token
		log.Printf("сессия восстановлена: %q", a.session.Email)
		a.enterApp()
	} else {
		log.Printf("сохранённой сессии нет — показываю вход")
	}

	if !*safeMode {
		a.RunTicker()
	}

	if *minimized {
		a.mw.Hide()
		log.Printf("окно скрыто (режим --minimized)")
	} else {
		a.mw.Show()
		a.mw.Activate()
		ensureOnScreen(a.mw)
		log.Printf("окно показано")
	}

	// Фоновая проверка совместимости: при блокирующих проблемах окно
	// с объяснением появится само (кнопка на экране входа — там же).
	if !previewActive() {
		a.autoCompatCheck()
	}

	// Через несколько секунд фиксируем, что окно действительно на экране:
	// помогает разбирать случаи «запустилось и сразу закрылось».
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("падение в контроле окна: %v\n%s", r, debug.Stack())
			}
		}()
		time.Sleep(4 * time.Second)
		if a.mw != nil {
			log.Printf("контроль через 4с: visible=%v running=%v", a.mw.Visible(), a.core.Running())
		}
	}()

	log.Printf("вход в цикл сообщений")
	a.mw.Run()
	// Если окно закрылось почти сразу и это не выход по действию пользователя —
	// фиксируем стек, чтобы разбирать «запустилось и выключилось» по факту.
	if elapsed := time.Since(startedAt); elapsed < 3*time.Second && !a.quitting {
		msg := fmt.Sprintf("окно закрылось само через %s после старта\n%s", elapsed.Round(time.Millisecond), debug.Stack())
		log.Print(msg)
		a.crashLog(msg)
	}
	log.Printf("цикл сообщений завершён — выход")
	a.core.Stop()
	walk.App().Exit(0)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// pauseConsole держит окно консоли открытым после выхода, иначе текст ошибки
// исчезает вместе с окном и пользователю нечего сообщить.
func pauseConsole() {
	fmt.Print("\nНажмите Enter, чтобы закрыть это окно...")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func sprint(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// writeCrash дописывает сообщение в crash.log (и в журнал).
func writeCrash(dir, msg string) {
	if f, err := os.OpenFile(filepath.Join(dir, "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		io.WriteString(f, msg+"\n\n")
		f.Close()
	}
}
