package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"jbvpn/win/internal/core"
)

// ---------- раздельное туннелирование по приложениям ----------
//
// Роли ядер разделены:
//   * Xray — транспорт (VLESS+Reality/WS, XTLS-Vision). Он проверен на всех
//     наших узлах, поэтому именно он держит соединение с сервером.
//   * sing-box — перехват трафика (TUN) и правила по процессам: Xray не умеет
//     сопоставлять соединение с программой, а sing-box умеет.
//
// Связка: sing-box TUN -> SOCKS 127.0.0.1:SocksPort -> Xray -> узел.
// Так разделение работает независимо от того, какой транспорт выбрал Xray.

// splitOn — включено ли раздельное туннелирование.
func (a *App) splitOn() bool { return a.split.Enabled }

// startSplit поднимает связку «Xray-транспорт + sing-box TUN».
func (a *App) startSplit(ctx context.Context, coreExe, cfgPath string, v *core.VLESS, hostIP string) error {
	sbExe := findSingBox()
	if sbExe == "" {
		return fmt.Errorf("не найден sing-box.exe рядом с программой")
	}

	// 1. Транспорт. TUN берёт на себя sing-box, поэтому Xray поднимается в
	// режиме локального прокси — иначе два адаптера спорят за маршрут по
	// умолчанию и трафик уходит в петлю.
	data, err := core.BuildXray(v, core.ModeProxy, hostIP)
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		return err
	}
	if err := a.core.CheckCtx(ctx, coreExe, cfgPath); err != nil {
		return fmt.Errorf("конфиг транспорта отклонён ядром: %v", err)
	}

	a.stopCores()
	// Снимаем и xray, и осиротевший sing-box из папки программы: старый
	// sing-box держит адаптер JBVPN, и без этого следующий запуск получит
	// «файл уже существует».
	killCoreProcesses(coreExe)
	startTransport := func() error {
		a.core.Stop()
		if err := a.core.StartCtx(ctx, coreExe, cfgPath, core.ModeProxy); err != nil {
			return fmt.Errorf("транспорт не поднялся: %w", err)
		}
		return nil
	}
	if err := startTransport(); err != nil {
		return err
	}

	// 2. Перехват и правила по процессам.
	sbCfg, err := core.BuildSingBoxChained(core.ModeTun, &a.split)
	if err != nil {
		a.core.Stop()
		return err
	}
	sbPath := filepath.Join(appDir(), "singbox.json")
	if err := os.WriteFile(sbPath, sbCfg, 0o600); err != nil {
		a.core.Stop()
		return err
	}
	if err := a.checkCached(ctx, sbExe, sbPath, sbCfg, true); err != nil {
		a.core.Stop()
		return fmt.Errorf("sing-box отклонил конфиг: %v", err)
	}

	// Адаптер JBVPN один на всю программу. Пока поднимался Xray (1–2 с),
	// старый процесс окончательно освободил устройство — теперь удаление
	// проходит с первого раза. Без ожидания Wintun 15 секунд «ждёт
	// устройство» и падает с «Cannot create a file when that file already
	// exists»: именно это ломало подключение в 1.9.7.
	a.sb.Stop()
	freeTunAdapter("JBVPN")

	var sbErr error
	for attempt := 0; attempt <= 2; attempt++ {
		if attempt > 0 {
			notReady := isTunNotReady(sbErr.Error())
			if notReady {
				a.logf("TUN не готов — жду драйвер и пробую снова (%d/3)", attempt+1)
			} else {
				a.logf("TUN занят — освобождаю адаптер и пробую снова (%d/3)", attempt+1)
			}
			a.sb.Stop()
			// Только sing-box: общий killCoreProcesses убивал заодно Xray, и
			// повторная попытка поднимала TUN без транспорта — sing-box потом
			// сыпал «127.0.0.1:10809 refused» (баг 1.9.10).
			killSingBox(sbExe)
			freeTunAdapter("JBVPN")
			select {
			case <-ctx.Done():
				a.core.Stop()
				return ctx.Err()
			case <-time.After(tunRetryDelay(attempt, notReady)):
			}
			// Страховка: если транспорт всё-таки умер (например, его снял
			// диспетчер устройств или он упал сам), поднимаем заново, иначе
			// sing-box останется без выхода.
			if !a.core.Running() {
				a.logf("транспорт остановился во время повтора — перезапускаю")
				if err := startTransport(); err != nil {
					return err
				}
			}
		}
		sbErr = a.sb.StartPortCtx(ctx, sbExe, sbPath, core.SBMixedPort)
		if sbErr == nil {
			break
		}
		if ctx.Err() != nil {
			a.core.Stop()
			return ctx.Err()
		}
		a.logf("sing-box: %v", sbErr)
		if !looksLikeAlreadyInit(sbErr.Error()) {
			break
		}
	}
	if sbErr != nil {
		a.sb.Stop()
		a.core.Stop()
		freeTunAdapter("JBVPN")
		return fmt.Errorf("раздельный туннель не поднялся: %w", sbErr)
	}
	// sing-box с auto_route обычно сам переводит 0.0.0.0/0 в туннель, но на
	// части машин (чужой VPN, фильтры WFP) этого не происходит: трафик идёт
	// мимо и подключение выглядит мёртвым. Проверяем и при необходимости
	// ставим маршрут вручную — раньше в режиме раздельного туннеля этой
	// проверки не было вовсе.
	a.ensureTunRouting(ctx, hostIP)
	a.tunServerIP = hostIP
	if len(a.split.Exes) == 0 {
		a.logf("Раздельный туннель включён, но список приложений пуст — весь трафик идёт в VPN")
	} else {
		a.logf("Раздельный туннель: %s · приложений %d", splitModeName(a.split.Mode), len(a.split.Exes))
	}
	return nil
}

// tunRetryDelay — пауза перед повтором поднятия TUN. Для ERROR_NOT_READY
// драйверу wintun нужно больше времени, чем для случая «адаптер занят».
func tunRetryDelay(attempt int, notReady bool) time.Duration {
	d := time.Duration(attempt) * time.Duration(900+attempt*300) * time.Millisecond
	if notReady {
		d += 1500 * time.Millisecond
	}
	return d
}

// singBoxNoise — служебные строки sing-box о штатном закрытии соединений
// приложениями (RST/abort). Раньше они шли в журнал как ERROR и выглядели
// как поломка VPN (диагностика 02.11.2026 23:00). Настоящие сбои
// («connection refused», «core stopped», «FATAL») проходят как есть.
func singBoxNoise(line string) bool {
	l := strings.ToLower(line)
	if strings.Contains(l, "refused") || strings.Contains(l, "fatal") ||
		strings.Contains(l, "cannot") || strings.Contains(l, "failed") {
		return false
	}
	for _, m := range []string{
		"connection download closed",
		"connection upload closed",
		"wsasend:",
		"an established connection was aborted",
		"an existing connection was forcibly closed",
	} {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

// stopCores глушит оба ядра: сначала sing-box (он держит адаптер), затем Xray.
func (a *App) stopCores() {
	if a.sb != nil {
		a.sb.Stop()
	}
	if a.core != nil {
		a.core.Stop()
	}
}

// splitModeName — человеческое название режима.
func splitModeName(mode string) string {
	if mode == "include" {
		return "только выбранные приложения в VPN"
	}
	return "выбранные приложения мимо VPN"
}

// saveSplit сохраняет настройки в сессию и обновляет подпись кнопки.
func (a *App) saveSplit() {
	a.split.Normalize()
	if a.session != nil {
		cp := a.split
		a.session.Split = &cp
		if a.session.Token != "" {
			if err := SaveSession(a.session); err != nil {
				a.logf("Настройки разделения не сохранены: %v", err)
			}
		}
	}
	a.updateSplitBtn()
}

// updateSplitBtn — подпись кнопки раздела: сразу видно, включено ли и сколько
// приложений выбрано, не открывая диалог.
func (a *App) updateSplitBtn() {
	if a.splitBtn == nil {
		return
	}
	text := "Раздельный туннель: выкл"
	if a.split.Enabled {
		text = fmt.Sprintf("Раздельный туннель: вкл · %d", len(a.split.Exes))
	}
	a.splitBtn.SetText(text)
}
