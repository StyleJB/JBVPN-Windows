package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"jbvpn/win/internal/core"
)

const appVersion = "1.11.23"

// cabinetURL — личный кабинет на сайте. Путь /account отдаёт 404:
// рабочая страница — /cabinet.html на независимом .online.
const cabinetURL = "https://jbvpn.online/cabinet.html"

type App struct {
	mw   *walk.MainWindow
	ni   *walk.NotifyIcon
	icon *walk.Icon
	api  *API
	core *Core
	sb   *Core // второе ядро (sing-box) — только для раздельного туннеля
	traf *Traffic

	// chkOK — кэш успешных проверок конфигов (ключ: ядро + содержимое).
	// «xray run -test» тратит ~4 секунды; без кэша это время уходит перед
	// каждой попыткой подключения, включая резервный транспорт.
	chkMu   sync.Mutex
	chkOK   map[string]bool
	session *Session

	// split — раздельное туннелирование по приложениям. Хранится в сессии
	// (DPAPI), применяется при подключении.
	split    core.SplitConfig
	splitBtn *BrandButton

	loginPanel     *walk.Composite
	emailHost      *walk.Composite
	passHost       *walk.Composite
	mainPanel      *walk.Composite
	emailEdit      *DarkEdit
	passEdit       *DarkEdit
	errLabel       *walk.Label
	loginBtn       *BrandButton
	regBtn         *BrandButton
	whoLabel       *walk.Label
	subLabel       *walk.Label
	devLabel       *walk.Label
	devRowHost     *walk.Composite
	primaryBtnHost *walk.Composite
	primaryBtn     *BrandButton
	devReg         *DeviceReg
	srvCombo       *walk.ComboBox
	modeCombo      *walk.ComboBox
	modeLabel      *walk.Label
	connectBtn     *NightHero
	hero           *NightHero
	nodeList       *NodeList
	seg            *Segmented
	nodeHost       *walk.Composite
	segHost        *walk.Composite
	logBtnHost     *walk.Composite
	logBtn         *BrandButton
	refreshBtn     *BrandButton
	autostartCB    *ToggleTile
	logBox         *walk.TextEdit

	// контейнеры под виджеты, которые создаются кодом (тема рисуется вручную)
	heroHost       *walk.Composite
	brandHost      *walk.Composite
	featHost       *walk.Composite
	loginBtnHost   *walk.Composite
	regBtnHost     *walk.Composite
	compatBtnHost  *walk.Composite
	refreshBtnHost *walk.Composite
	cabBtnHost     *walk.Composite
	autostartHost  *walk.Composite
	exitBtnHost    *walk.Composite
	splitBtnHost   *walk.Composite

	// Кастомная шапка окна: хост полосы и три кнопки управления.
	titleBarHost *walk.Composite
	winMinHost   *walk.Composite
	winMaxHost   *walk.Composite
	winCloseHost *walk.Composite
	winMinBtn    *BrandButton
	winMaxBtn    *BrandButton
	winCloseBtn  *BrandButton
	chrome       *customChrome

	cfg         *AppConfig
	key         *Key
	servers     []Server
	connected   bool
	startedAt   time.Time
	busy        bool
	quitting    bool
	autoConnect bool
	safeMode    bool
	assignWait  bool // показали «выберите файл в кабинете» — браузер уже открыт
	assignPoll  bool // фоновая проверка: файл уже назначен?

	// proxyOn — системный прокси включён именно этой программой в текущей
	// сессии. Нужен, чтобы гарантированно снять настройку при выходе,
	// обрыве ядра и падении: иначе Windows остаётся с ProxyEnable=1 на
	// 127.0.0.1:10808 и «пропадает интернет».
	proxyOn atomic.Bool

	// wantUp — пользователь держит подключение включённым. После обрыва ядра
	// это повод поднять туннель заново, а нажатое «Отключить» — нет.
	wantUp atomic.Bool
	// lastVariant — индекс транспорта, который поднялся в прошлый раз. После
	// обрыва начинаем с него: если провайдер начал резать Reality, ждать его
	// таймаут повторно бессмысленно.
	lastVariant int

	// Подключение можно прервать на любом шаге: кнопка остаётся активной и
	// показывает «ОТМЕНИТЬ». connecting — идёт попытка поднять туннель,
	// connectCancel рвёт текущую попытку (перебор транспортов, проверку).
	connecting    atomic.Bool
	connectMu     sync.Mutex
	connectCancel context.CancelFunc
	// tunServerIP — адрес узла, к которому проложен прямой маршрут при
	// ручной настройке TUN: снимаем его при отключении.
	tunServerIP string

	// Smart Node: задержки до узлов, выбранный узел и защита списка от
	// рекурсивных событий «сменился индекс».
	latMu       sync.Mutex
	lat         map[string]int
	ws          map[string]bool
	srvMu       sync.Mutex
	srvIDs      []string
	selNode     string
	srvUpdating bool
	pingStop    chan struct{}
	pingOnce    sync.Once

	// apps — кэш списка установленных программ для окна раздельного туннеля.
	apps []installedApp
	// trayIcons — иконки состояния трея (создаются один раз).
	trayIdle *walk.Icon
	trayOn   *walk.Icon
	trayWait *walk.Icon

	logMu  sync.Mutex
	logBuf []string
}

func NewApp() *App {
	a := &App{api: NewAPI(), session: LoadSession()}
	// Отпечаток ПК уходит в каждом запросе: сервер по нему отдаёт ключ именно
	// этого устройства и ведёт учёт слотов в кабинете.
	a.api.FP = deviceFingerprint()
	a.core = NewCore(func(line string) { a.logf("%s", line) })
	a.core.SetOnStop(func(msg string) {
		// Xray — единственный выход для sing-box (SOCKS 127.0.0.1:10809).
		// Если транспорт умер, а TUN остался, sing-box продолжает ловить DNS
		// системы и слать запросы в мёртвый порт: «нет интернета» во всей
		// машине, хотя окно может ещё показывать «Подключено». Поэтому при
		// аварии Xray сначала гасим sing-box и убираем адаптер, и только
		// потом сообщаем об обрыве.
		if a.sb != nil && a.sb.Running() {
			a.sb.Stop()
		}
		a.removeTunRoutes()
		deleteTunAdapter("JBVPN")
		a.ui(func() {
			// Ядро умерло — системный прокси, если его включали мы, держать
			// больше нельзя: он указывает на мёртвый порт 127.0.0.1:10808.
			a.clearSystemProxy()
			if !a.connected {
				return
			}
			a.connected = false
			a.setBusy(false)
			a.connectBtn.SetOn(false)
			a.setStatus("Соединение прервано", colDanger)
			if a.traf != nil {
				a.traf.Stop()
			}
			a.notify("JB VPN", "Соединение прервано: "+msg)
			// Ядро упало само (сеть, смена Wi-Fi, блокировка транспорта).
			// Если человек не отключался сам — поднимаем туннель заново.
			if a.wantUp.Load() && !a.quitting {
				a.setStatus("Соединение прервано · переподключаюсь…", colDanger)
				go a.reconnectLoop()
			}
		})
	})
	a.sb = NewCore(func(line string) {
		if singBoxNoise(line) {
			return
		}
		a.logf("sing-box: %s", line)
	})
	a.sb.SetOnStop(func(msg string) {
		// Раздельный туннель держится на sing-box: его падение означает
		// обрыв так же, как падение Xray.
		a.ui(func() {
			if !a.connected || a.quitting {
				return
			}
			a.core.Stop()
			a.connected = false
			a.setBusy(false)
			a.connectBtn.SetOn(false)
			a.setStatus("Соединение прервано", colDanger)
			if a.traf != nil {
				a.traf.Stop()
			}
			a.notify("JB VPN", "Соединение прервано: "+msg)
			if a.wantUp.Load() {
				a.setStatus("Соединение прервано · переподключаюсь…", colDanger)
				go a.reconnectLoop()
			}
		})
	})
	a.pingStop = make(chan struct{})
	a.traf = NewTraffic()
	return a
}

// ---------- лог ----------

func (a *App) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	stamp := time.Now().Format("15:04:05")
	a.logMu.Lock()
	a.logBuf = append(a.logBuf, stamp+"  "+line)
	if len(a.logBuf) > 400 {
		a.logBuf = a.logBuf[len(a.logBuf)-400:]
	}
	a.logMu.Unlock()
	log.Print(line)
	a.ui(a.renderLogs)
}

func (a *App) renderLogs() {
	a.logMu.Lock()
	txt := strings.Join(a.logBuf, "\r\n")
	a.logMu.Unlock()
	if a.logBox != nil {
		a.logBox.SetText(txt)
	}
}

// ---------- окно ----------

func (a *App) Build() error {
	// Иконка не должна быть nil: walk падает с nil pointer, если передать
	// пустой *walk.Icon в свойство окна. Поэтому берём файл, а при неудаче —
	// иконку, вшитую в exe (ресурс), и только потом оставляем nil.
	if ico, err := walk.NewIconFromFile(filepath.Join(exeDir(), "app.ico")); err == nil && ico != nil {
		a.icon = ico
	} else {
		if err != nil {
			log.Printf("app.ico не загрузился (%v) — использую встроенную иконку", err)
		}
		// Сначала пробуем иконку из ресурсов самого exe (брендовая),
		// затем — стандартную, лишь бы свойство окна не осталось nil.
		// rsrc кладёт группу иконок с id 2; на всякий случай пробуем 1.
		for _, id := range []int{2, 1} {
			if emb, rerr := walk.NewIconFromResourceId(id); rerr == nil && emb != nil {
				a.icon = emb
				break
			} else {
				log.Printf("иконка из ресурса exe (id=%d) не загрузилась: %v", id, rerr)
			}
		}
		if a.icon == nil {
			if stock := walk.IconApplication(); stock != nil {
				a.icon = stock
			}
		}
	}

	serversModel := []string{"— сервер не выбран —"}

	mwDef := MainWindow{
		AssignTo: &a.mw,
		Title:    "JB VPN",
		Size:     SS(560, 918),
		MinSize:  SS(500, 820),
		Layout:   VBox{MarginsZero: true, Spacing: 0},
		Children: []Widget{
			// Тёмный фон бренда: градиент на всё окно, поверх него — панели.
			GradientComposite{
				// walk ждёт walk.Color/uint32/float64: необёрнутая константа
				// приходит как int и даёт ErrInvalidType при создании окна.
				Color1:   walk.Color(colBgTop),
				Color2:   walk.Color(colBgBottom),
				Vertical: true,
				Layout:   VBox{MarginsZero: true, Spacing: 0},
				Children: []Widget{
					// Кастомная шапка окна: системный заголовок убран, кнопки
					// «свернуть / восстановить / закрыть» живут здесь, в правом
					// верхнем углу. Полоса также служит зоной перетаскивания
					// (WM_NCHITTEST → HTCAPTION в chrome.go).
					Composite{
						AssignTo: &a.titleBarHost,
						MinSize:  SS(0, 38),
						MaxSize:  SS(0, 38),
						Layout:   HBox{Margins: SM(Margins{Left: 20, Top: 4, Right: 10, Bottom: 2}), Spacing: 4},
						Children: []Widget{
							Label{
								Text:      "JB VPN",
								Font:      Font{Family: "Segoe UI Semibold", PointSize: PT(9), Bold: true},
								TextColor: walk.Color(colMuted),
							},
							HSpacer{},
							Composite{AssignTo: &a.winMinHost, MinSize: SS(38, 28), MaxSize: SS(38, 28), Layout: VBox{MarginsZero: true}},
							Composite{AssignTo: &a.winMaxHost, MinSize: SS(38, 28), MaxSize: SS(38, 28), Layout: VBox{MarginsZero: true}},
							Composite{AssignTo: &a.winCloseHost, MinSize: SS(38, 28), MaxSize: SS(38, 28), Layout: VBox{MarginsZero: true}},
						},
					},
					// Шапка с логотипом рисуется вручную (theme.go: HeroBand).
					Composite{
						AssignTo: &a.brandHost,
						MinSize:  SS(0, 104),
						MaxSize:  SS(0, 104),
						Layout:   VBox{MarginsZero: true, Spacing: 0},
					},
					// Экран входа
					Composite{
						AssignTo: &a.loginPanel,
						Layout:   VBox{Margins: SM(Margins{Left: 22, Top: 6, Right: 22, Bottom: 18}), Spacing: 8},
						Children: []Widget{
							VSpacer{},
							// Заголовок в палитре «Ночного пульта»: белое имя экрана,
							// под ним — спокойная строка-пояснение.
							Label{Text: "Вход в личный кабинет", Font: Font{Family: "Segoe UI Semibold", PointSize: PT(14), Bold: true}, TextColor: walk.Color(colText)},
							Label{Text: "Ключ доступа к узлам JB VPN · до 3 устройств на аккаунт", Font: Font{Family: "Segoe UI", PointSize: PT(9)}, TextColor: walk.Color(colMuted)},
							VSpacer{MinSize: Size{Height: S(2)}},
							Label{Text: "Email", Font: Font{Family: "Segoe UI Semibold", PointSize: PT(9), Bold: true}, TextColor: walk.Color(colDim)},
							Composite{AssignTo: &a.emailHost, MinSize: SS(0, 38), MaxSize: SS(0, 38),
								Layout: VBox{MarginsZero: true, Spacing: 0}},
							Label{Text: "Пароль", Font: Font{Family: "Segoe UI Semibold", PointSize: PT(9), Bold: true}, TextColor: walk.Color(colDim)},
							Composite{AssignTo: &a.passHost, MinSize: SS(0, 38), MaxSize: SS(0, 38),
								Layout: VBox{MarginsZero: true, Spacing: 0}},
							VSpacer{MinSize: Size{Height: S(2)}},
							Composite{
								Layout: HBox{Spacing: 8},
								Children: []Widget{
									Composite{AssignTo: &a.loginBtnHost, MinSize: SS(178, 40), MaxSize: SS(178, 40), Layout: VBox{MarginsZero: true, Spacing: 0}},
									Composite{AssignTo: &a.regBtnHost, MinSize: SS(172, 40), MaxSize: SS(172, 40), Layout: VBox{MarginsZero: true, Spacing: 0}},
									HSpacer{},
								},
							},
							// Карточка преимуществ — та же «стеклянная» плитка, что
							// и блоки основного экрана.
							Label{Text: "ЧТО ДАЁТ JB VPN", Font: Font{Family: "Segoe UI Semibold", PointSize: PT(8), Bold: true}, TextColor: walk.Color(colDim)},
							Composite{
								AssignTo: &a.featHost,
								MinSize:  SS(0, 116),
								MaxSize:  SS(0, 116),
								Layout:   VBox{MarginsZero: true, Spacing: 0},
							},
							Composite{AssignTo: &a.compatBtnHost, MinSize: SS(200, 30), MaxSize: SS(200, 30), Layout: VBox{MarginsZero: true, Spacing: 0}},
							Label{AssignTo: &a.errLabel, Text: "", Font: Font{Family: "Segoe UI", PointSize: PT(9)}, TextColor: walk.Color(0x006C5DFF)},
							Label{Text: "Нет аккаунта? Регистрация — бесплатно, тарифы на jbvpn.ru", Font: Font{Family: "Segoe UI", PointSize: PT(9)}, TextColor: walk.Color(colMuted)},
							VSpacer{},
						},
					},
					// Основной экран — «Ночной пульт»: карточки, орб, узлы, плитки.
					Composite{
						AssignTo: &a.mainPanel,
						Visible:  false,
						Layout:   VBox{Margins: SM(Margins{Left: 20, Top: 6, Right: 20, Bottom: 12}), Spacing: 9},
						Children: []Widget{
							// Кому принадлежит окно и до какого числа подписка.
							Composite{
								Layout: HBox{MarginsZero: true, Spacing: 0},
								Children: []Widget{
									Label{AssignTo: &a.whoLabel, Text: "", Font: Font{Family: "Segoe UI Semibold", PointSize: PT(10), Bold: true}, TextColor: walk.Color(colText)},
									HSpacer{},
									Label{AssignTo: &a.subLabel, Text: "", TextColor: walk.Color(colMuted)},
								},
							},
							// Строка устройства: «Устройство №2 из 5» + «Сделать основным».
							Composite{
								AssignTo: &a.devRowHost,
								Layout:   HBox{MarginsZero: true, Spacing: 8},
								Children: []Widget{
									Label{AssignTo: &a.devLabel, Text: "", TextColor: walk.Color(colMint)},
									HSpacer{},
									Composite{AssignTo: &a.primaryBtnHost, MinSize: SS(188, 26), MaxSize: SS(188, 26),
										Layout: VBox{MarginsZero: true, Spacing: 0}},
								},
							},
							// Герой-карточка: круглая кнопка подключения с неоновым кольцом.
							Composite{
								AssignTo: &a.heroHost,
								MinSize:  SS(0, 176),
								MaxSize:  SS(0, 176),
								Layout:   VBox{MarginsZero: true, Spacing: 0},
							},
							// Карточка со списком узлов (Smart Node + серверы с пингом).
							Composite{
								AssignTo: &a.nodeHost,
								Layout:   VBox{MarginsZero: true, Spacing: 0},
							},
							// Режим работы: переключатель TUN / прокси.
							Composite{
								Layout: HBox{MarginsZero: true, Spacing: 8},
								Children: []Widget{
									Label{AssignTo: &a.modeLabel, Text: "Режим", TextColor: walk.Color(colMuted)},
									HSpacer{},
									Composite{AssignTo: &a.segHost, MinSize: SS(196, 26), MaxSize: SS(196, 26), Layout: VBox{MarginsZero: true, Spacing: 0}},
								},
							},
							// Плитки: раздельный туннель и автозапуск.
							Composite{
								Layout: HBox{MarginsZero: true, Spacing: 8},
								Children: []Widget{
									Composite{AssignTo: &a.splitBtnHost, MinSize: SS(200, 44), MaxSize: SS(200, 44), Layout: VBox{MarginsZero: true, Spacing: 0}},
									Composite{AssignTo: &a.autostartHost, MinSize: SS(0, 44), MaxSize: SS(0, 44), Layout: VBox{MarginsZero: true, Spacing: 0}},
								},
							},
							// Нижние действия.
							Composite{
								Layout: HBox{MarginsZero: true, Spacing: 8},
								Children: []Widget{
									Composite{AssignTo: &a.refreshBtnHost, MinSize: SS(118, 28), MaxSize: SS(118, 28), Layout: VBox{MarginsZero: true, Spacing: 0}},
									Composite{AssignTo: &a.cabBtnHost, MinSize: SS(86, 28), MaxSize: SS(86, 28), Layout: VBox{MarginsZero: true, Spacing: 0}},
									Composite{AssignTo: &a.logBtnHost, MinSize: SS(86, 28), MaxSize: SS(86, 28), Layout: VBox{MarginsZero: true, Spacing: 0}},
									HSpacer{},
									Composite{AssignTo: &a.exitBtnHost, MinSize: SS(76, 28), MaxSize: SS(76, 28), Layout: VBox{MarginsZero: true, Spacing: 0}},
								},
							},
							// Журнал: скрыт по умолчанию, открывается кнопкой «Журнал».
							TextEdit{AssignTo: &a.logBox, Visible: false, ReadOnly: true, VScroll: true, MinSize: Size{Height: 110}, MaxLength: 200000, Font: Font{Family: "Consolas", PointSize: PT(9)}},
							// Скрытые системные ComboBox — источники выбора узла и режима.
							ComboBox{AssignTo: &a.srvCombo, Visible: false, Model: serversModel, OnCurrentIndexChanged: func() { a.onServerChanged() }},
							ComboBox{AssignTo: &a.modeCombo, Visible: false, Model: modeChoices(), CurrentIndex: 0},
						},
					},
				},
			},
		},
	}

	if err := mwDef.Create(); err != nil {
		return err
	}

	// Шапка бренда (логотип + название) рисуется вручную: см. theme.go.
	if _, err := NewHeroBand(a.brandHost); err != nil {
		log.Printf("шапка бренда не создана: %v", err)
	}
	// Карточка преимуществ внизу экрана входа.
	if a.featHost != nil {
		if _, err := NewFeatureCard(a.featHost); err != nil {
			log.Printf("карточка преимуществ не создана: %v", err)
		}
	}

	mkBtn := func(host *walk.Composite, text string, kind int, onClick func()) *BrandButton {
		if host == nil {
			return nil
		}
		b, err := NewBrandButton(host, text, kind)
		if err != nil {
			log.Printf("кнопка «%s» не создана: %v", text, err)
			return nil
		}
		b.SetOnClick(onClick)
		return b
	}
	// --- Кастомная шапка окна -------------------------------------------
	// Окно переводится в безрамочный режим сразу после создания; три кнопки
	// справа сверху повторяют системные «свернуть / развернуть / закрыть».
	a.chrome = newCustomChrome(a.mw, S(38))
	// Правая полоса шапки занята кнопками: 10 (правый отступ) + 3×38 + 2×4.
	a.chrome.SetDeadRight(S(10) + 3*S(38) + 2*S(4))
	a.winMinBtn = mkBtn(a.winMinHost, "—", BtnGhost, func() { a.chrome.Minimize() })
	a.winMaxBtn = mkBtn(a.winMaxHost, "□", BtnGhost, func() { a.toggleMaximize() })
	a.winCloseBtn = mkBtn(a.winCloseHost, "×", BtnGhost, func() { a.chrome.Close() })

	// Поля ввода — собственный контрол DarkEdit: системный EDIT при включённых
	// визуальных стилях всегда заливает себя белым и ломает тёмную тему.
	if a.emailHost != nil {
		if de, err := NewDarkEdit(a.emailHost, "you@example.com", false); err == nil {
			de.SetMaxLength(120)
			de.SetOnSubmit(func() { a.doAuth(false) })
			de.SetOnChanged(func() {
				if a.emailEdit != nil && a.emailEdit.ErrState() {
					a.setErr("")
				}
			})
			a.emailEdit = de
		} else {
			log.Printf("поле Email не создано: %v", err)
		}
	}
	if a.passHost != nil {
		if de, err := NewDarkEdit(a.passHost, "пароль", true); err == nil {
			de.SetMaxLength(120)
			de.SetOnSubmit(func() { a.doAuth(false) })
			de.SetOnChanged(func() {
				if a.passEdit != nil && a.passEdit.ErrState() {
					a.setErr("")
				}
			})
			a.passEdit = de
		} else {
			log.Printf("поле пароля не создано: %v", err)
		}
	}
	a.loginBtn = mkBtn(a.loginBtnHost, "Войти", BtnPrimary, func() { a.doAuth(false) })
	a.regBtn = mkBtn(a.regBtnHost, "Создать аккаунт", BtnGhost, func() { a.doAuth(true) })
	mkBtn(a.compatBtnHost, "Проверка совместимости", BtnGhost, func() { a.showCompat() })
	a.refreshBtn = mkBtn(a.refreshBtnHost, "Обновить ключ", BtnGhost, func() { a.refreshAsync(true) })
	// Основное устройство: кнопка видна, только когда этот ПК — не основное.
	a.primaryBtn = mkBtn(a.primaryBtnHost, "Сделать основным", BtnGhost, func() { a.makePrimary() })
	if a.primaryBtn != nil {
		a.primaryBtn.SetVisible(false)
	}
	a.splitBtn = mkBtn(a.splitBtnHost, "Раздельный туннель: выкл", BtnGhost, func() { a.showSplit() })
	mkBtn(a.cabBtnHost, "Кабинет", BtnGhost, func() { openURL(cabinetURL) })
	mkBtn(a.exitBtnHost, "Выйти", BtnGhost, func() { a.logout() })
	if tt, err := NewToggleTile(a.autostartHost, "Автозапуск", "с Windows", autostartEnabled()); err == nil {
		tt.SetOnChanged(func() { a.onAutostart() })
		a.autostartCB = tt
	} else {
		log.Printf("плитка автозапуска не создана: %v", err)
	}
	// Журнал: показываем/прячем лог, чтобы основной экран оставался чистым.
	a.logBtn = mkBtn(a.logBtnHost, "Журнал", BtnGhost, func() {
		if a.logBox == nil {
			return
		}
		v := !a.logBox.Visible()
		a.logBox.SetVisible(v)
		if v {
			a.renderLogs()
			_ = a.logBox.SetFocus()
		}
	})

	a.mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		// Если значок в трее не создался, прятать окно нельзя — иначе программу
		// невозможно вернуть на экран. В этом случае закрываемся по-настоящему.
		if a.quitting || a.ni == nil {
			a.quitting = true
			return
		}
		*canceled = true
		a.hideToTray()
	})

	// Круглая кнопка подключения с неоновым кольцом (night.go).
	if a.heroHost != nil {
		hero, herr := NewNightHero(a.heroHost)
		if herr != nil {
			return herr
		}
		hero.SetOnClick(a.toggle)
		hero.SetMinMaxSize(walk.Size{Height: S(176)}, walk.Size{Height: S(176)})
		a.hero = hero
		a.connectBtn = hero
		if a.logBox != nil {
			a.hero.SetSub("VLESS · " + appVersion)
		}
	}
	// Список узлов: Smart Node + серверы с пингом.
	if a.nodeHost != nil {
		if nl, nerr := NewNodeList(a.nodeHost); nerr == nil {
			nl.SetOnPick(func(i int) { a.pickNode(i) })
			a.nodeList = nl
		} else {
			log.Printf("список узлов не создан: %v", nerr)
		}
	}
	// Переключатель режима TUN / прокси.
	if a.segHost != nil {
		opts := []string{"VPN (TUN)", "Прокси"}
		if legacyWindows() {
			opts = []string{"Прокси"}
		}
		if sg, serr := NewSegmented(a.segHost, opts, 0); serr == nil {
			sg.SetOnChange(func(i int) {
				if a.modeCombo != nil {
					if legacyWindows() {
						_ = a.modeCombo.SetCurrentIndex(0)
						return
					}
					_ = a.modeCombo.SetCurrentIndex(i)
				}
			})
			if legacyWindows() {
				sg.SetDisabled(true)
			}
			a.seg = sg
		} else {
			log.Printf("переключатель режима не создан: %v", serr)
		}
	}

	if legacyWindows() {
		// На Win7/8 драйвер TUN не поддерживается, а разделение без него
		// невозможно: честно скрываем строку, а не показываем нерабочую кнопку.
		if a.splitBtnHost != nil {
			a.splitBtnHost.SetVisible(false)
		}
	}
	if legacyWindows() && a.modeLabel != nil {
		// Честно объясняем ограничение, а не прячем режим молча.
		a.modeLabel.SetText("Режим · " + winName() + ": доступен прокси")
	}
	a.updateSplitBtn()
	a.setupTray()
	a.wireEnterKey()
	return nil
}

func (a *App) wireEnterKey() {
	a.mw.KeyDown().Attach(func(key walk.Key) {
		if key == walk.KeyReturn && a.loginPanel.Visible() {
			a.doAuth(false)
		}
	})
}

func (a *App) setupTray() {
	if a.safeMode {
		log.Printf("трей отключён (безопасный режим)")
		return
	}
	ni, err := walk.NewNotifyIcon(a.mw)
	if err != nil {
		// Раньше здесь был просто return и причина терялась. Теперь видно,
		// почему окно закрывается по крестику вместо сворачивания в трей.
		log.Printf("значок в трее не создан: %v", err)
		return
	}
	a.ni = ni
	_ = ni.SetToolTip("JB VPN")
	if a.icon != nil {
		_ = ni.SetIcon(a.icon)
	}
	menu := ni.ContextMenu()
	add := func(text string, fn func()) {
		act := walk.NewAction()
		_ = act.SetText(text)
		act.Triggered().Attach(fn)
		_ = menu.Actions().Add(act)
	}
	add("Показать", func() { a.showWindow() })
	add("Подключить / отключить", func() { a.toggle() })
	add("Открыть журнал", func() {
		if currentLogPath != "" {
			openInExplorer(currentLogPath)
		}
	})
	add("Проверка совместимости", func() { a.showCompat() })
	add("Диагностика", func() { a.runDiag() })
	add("Выход", func() { a.quit() })
	if err := ni.SetVisible(true); err != nil {
		log.Printf("значок в трее не показан: %v", err)
	}
	a.syncTray()
	log.Printf("значок в трее создан")
}

// runDiag собирает отчёт по кнопке из трея: при «не запускается» это первый
// шаг, который не требует помнить параметры командной строки.
func (a *App) runDiag() {
	a.goSafe("diag", func() {
		out, err := writeDiagFile()
		if err != nil {
			a.logf("Диагностика не сохранена: %v", err)
			return
		}
		a.logf("Диагностика сохранена: %s", out)
		openInExplorer(out)
	})
}

// toggleMaximize — кнопка «развернуть / восстановить» в собственной шапке.
func (a *App) toggleMaximize() {
	if a.chrome == nil {
		return
	}
	a.chrome.ToggleMaximize()
}

func (a *App) showWindow() {
	a.mw.Show()
	a.mw.Activate()
}

func (a *App) hideToTray() {
	if a.ni == nil {
		return
	}
	a.mw.Hide()
	if !a.connected {
		a.notify("JB VPN", "Свёрнуто в трей. Подключение — через значок рядом с часами.")
	}
}

func (a *App) notify(title, msg string) {
	if a.ni != nil {
		_ = a.ni.ShowInfo(title, msg)
	}
}

func (a *App) quit() {
	if !a.quitting {
		close(a.pingStop)
	}
	a.quitting = true
	a.disconnect()
	if a.session != nil && a.session.Token != "" {
		_ = SaveSession(a.session)
	}
	if a.ni != nil {
		_ = a.ni.SetVisible(false)
	}
	a.mw.Close()
}

// ---------- авторизация ----------

func (a *App) doAuth(register bool) {
	if a.busy {
		return
	}
	email := strings.TrimSpace(a.emailEdit.Text())
	pass := a.passEdit.Text()
	if email == "" || pass == "" {
		a.setErr("Укажите email и пароль")
		return
	}
	a.setErr("")
	a.setBusy(true)
	a.goSafe("auth", func() {
		var acc *Account
		var err error
		if register {
			acc, err = a.api.Register(email, pass, "")
		} else {
			acc, err = a.api.Login(email, pass)
		}
		a.ui(func() {
			a.setBusy(false)
			if err != nil {
				a.setErr(humanErr(err))
				return
			}
			a.session = &Session{Token: a.api.Token, Email: acc.Email, Mode: "tun"}
			_ = SaveSession(a.session)
			a.enterApp()
		})
	})
}

func humanErr(err error) string {
	if e, ok := err.(*APIError); ok {
		return e.Human()
	}
	return err.Error()
}

func (a *App) setErr(msg string) {
	if a.errLabel != nil {
		a.errLabel.SetText(msg)
	}
	// Подсвечиваем проблемное поле красной рамкой.
	low := strings.ToLower(msg)
	if a.emailEdit != nil {
		a.emailEdit.SetError(msg != "" && strings.Contains(low, "email"))
	}
	if a.passEdit != nil {
		a.passEdit.SetError(msg != "" && strings.Contains(low, "парол"))
	}
}

func (a *App) enterApp() {
	if a.session == nil {
		a.session = &Session{}
	}
	if a.loginPanel != nil {
		a.loginPanel.SetVisible(false)
	}
	if a.mainPanel != nil {
		a.mainPanel.SetVisible(true)
	}
	if a.session.Email != "" {
		a.mw.SetTitle("JB VPN — " + a.session.Email)
	}
	a.logf("Вход выполнен: %s", a.session.Email)
	a.setSelectedNodeID(a.session.Node)
	if a.session.Split != nil {
		a.split = *a.session.Split
		a.split.Normalize()
	}
	a.updateSplitBtn()
	if a.autostartCB != nil {
		a.autostartCB.SetChecked(autostartEnabled())
	}
	a.refreshAsync(false)
}

func (a *App) logout() {
	a.disconnect()
	a.api.Logout()
	ClearSession()
	a.session = &Session{}
	a.setSelectedNodeID("")
	a.latMu.Lock()
	a.lat = nil
	a.ws = nil
	a.latMu.Unlock()
	a.cfg = nil
	a.key = nil
	a.devReg = nil
	if a.primaryBtn != nil {
		a.primaryBtn.SetVisible(false)
	}
	a.mainPanel.SetVisible(false)
	a.loginPanel.SetVisible(true)
	a.mw.SetTitle("JB VPN")
	a.passEdit.SetText("")
	a.setErr("")
}

// ---------- данные ----------

func (a *App) refreshAsync(rotate bool) {
	if a.busy || a.api.Token == "" {
		return
	}
	a.setBusy(true)
	a.goSafe("refresh", func() {
		if rotate {
			if _, err := a.api.Rotate(); err != nil {
				a.ui(func() {
					a.setBusy(false)
					a.setErr(humanErr(err))
				})
				return
			}
		}
		// Автоучёт устройства: первый запуск с этого ПК сам занимает слот
		// тарифа, повторный — только отмечает «онлайн» (см. /device/auto).
		var connErr error
		if a.api.FP != "" {
			if reg, derr := a.api.DeviceAuto(); derr != nil {
				if e, ok := derr.(*APIError); ok && e.Code == "devices_limit_reached" {
					// Свободных файлов нет. Сервер отдал ссылку на кабинет с
					// подписанным токеном: человек назначает программе любой
					// свой файл, программа подхватывает его сама (pollAssign).
					a.logf("Свободных файлов нет — выберите файл для этого компьютера в кабинете")
					link := e.URL
					a.ui(func() {
						a.devLabel.SetText("Выберите файл в кабинете — программа подключится сама")
						if link != "" && !a.assignWait {
							a.assignWait = true
							openURL(link)
						}
					})
					a.pollAssign()
				} else if _, ok := derr.(*APIError); !ok {
					// Сервер не ответил: не долбим его вторым запросом — иначе
					// в журнале две одинаковые ошибки подряд.
					a.logf("Учёт устройства недоступен: %s", humanErr(derr))
					connErr = derr
				} else {
					a.logf("Учёт устройства недоступен: %s", humanErr(derr))
				}
			} else if reg != nil {
				a.ui(func() { a.showDevice(reg) })
			}
		}
		if connErr != nil {
			a.ui(func() {
				a.setBusy(false)
				a.setErr(humanErr(connErr))
			})
			return
		}
		cfg, err := a.api.Config()
		a.ui(func() {
			a.setBusy(false)
			if err != nil {
				a.logf("Ошибка загрузки настроек: %s", humanErr(err))
				if e, ok := err.(*APIError); ok && e.Code == "unauthorized" {
					a.logout()
				}
				return
			}
			a.applyConfig(cfg)
		})
	})
}

func (a *App) applyConfig(cfg *AppConfig) {
	a.cfg = cfg
	a.key = cfg.Key
	if a.autoConnect {
		a.autoConnect = false
		a.connectAsync()
	}
	a.servers = cfg.Servers

	if cfg.Account != nil {
		a.whoLabel.SetText(cfg.Account.Email)
	}
	if cfg.Subscription != nil {
		if cfg.Subscription.Active() {
			a.subLabel.SetText(fmt.Sprintf("Подписка активна · %d дн.", cfg.Subscription.DaysLeft))
		} else {
			a.subLabel.SetText("Подписка не активна")
		}
	}

	// Список узлов с задержками. Выбранный пункт — из профиля; если его нет,
	// подсвечиваем узел действующего ключа.
	if a.selectedNodeID() == "" && cfg.Key != nil {
		if s, ok := a.serverByID(cfg.Key.Server); ok {
			a.setSelectedNodeID(s.ID)
		}
	}
	a.refreshServerModel()
	a.pingOnce.Do(func() { go a.pingLoop() })

	if cfg.Key != nil {
		name := cfg.Key.ServerName
		if name == "" && cfg.Key.Vless != nil {
			name = "выданный ключ"
		}
		a.setInfo("Ключ: " + name)
	} else {
		a.setInfo("Ключ не выдан — нажмите «Обновить ключ»")
	}
}

// showDevice показывает, каким устройством программа вошла в кабинет.
func (a *App) showDevice(reg *DeviceReg) {
	if a.devLabel == nil || reg == nil {
		return
	}
	n, limit := reg.Devices.Used, reg.Devices.Limit
	slot := reg.Slot
	if d := reg.Device; d != nil && d.Slot > 0 {
		slot = d.Slot
	}
	txt := ""
	if slot > 0 {
		txt = "Устройство №" + itoa(slot)
		if limit > 0 {
			txt += " из " + itoa(limit)
		}
	}
	if n > 0 && limit > 0 {
		txt += " · занято " + itoa(n) + "/" + itoa(limit)
	}
	if reg.Created {
		txt += " · добавлено в кабинет"
	}
	a.devReg = reg
	isMain := reg.Device != nil && reg.Device.Main
	if isMain {
		txt += " · основное"
	}
	a.devLabel.SetText(txt)
	if a.primaryBtn != nil {
		a.primaryBtn.SetVisible(!isMain && reg.Device != nil && reg.Device.ID > 0)
	}
}

// makePrimary — назначить этот ПК основным устройством аккаунта.
// Сервер снимает отметку с прежнего основного, ключи и слоты не меняются.
func (a *App) makePrimary() {
	reg := a.devReg
	if reg == nil || reg.Device == nil || reg.Device.ID <= 0 || a.busy {
		return
	}
	id := reg.Device.ID
	if a.primaryBtn != nil {
		a.primaryBtn.SetText("Назначаю…")
	}
	a.goSafe("primary", func() {
		dl, err := a.api.SetPrimary(id)
		a.ui(func() {
			if a.primaryBtn != nil {
				a.primaryBtn.SetText("Сделать основным")
			}
			if err != nil {
				a.logf("Не удалось назначить основное устройство: %s", humanErr(err))
				return
			}
			if dl != nil {
				reg.Devices = *dl
			}
			if reg.Device != nil {
				reg.Device.Main = true
			}
			a.showDevice(reg)
			a.logf("Этот компьютер назначен основным устройством аккаунта")
		})
	})
}

// pollAssign ждёт, пока в кабинете один из файлов назначат этому компьютеру.
// Как только сервер видит привязку по fp, программа подхватывает ключ и
// обновляет настройки — без перезапуска и повторного входа.
func (a *App) pollAssign() {
	a.ui(func() {
		if a.assignPoll {
			return
		}
		a.assignPoll = true
	})
	a.goSafe("assign-wait", func() {
		defer func() { a.ui(func() { a.assignPoll = false }) }()
		for i := 0; i < 90; i++ { // ~12 минут
			time.Sleep(8 * time.Second)
			if a.quitting || a.api.Token == "" {
				return
			}
			reg, err := a.api.DeviceAuto()
			if err != nil {
				continue
			}
			a.ui(func() {
				a.assignWait = false
				a.showDevice(reg)
				a.logf("Файл назначен этому компьютеру — подключаю")
			})
			time.Sleep(1500 * time.Millisecond) // даём текущему refresh завершиться
			a.refreshAsync(false)
			return
		}
	})
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func (a *App) setBusy(b bool) {
	a.busy = b
	state := !b
	if a.loginBtn != nil {
		a.loginBtn.SetEnabled(state)
		a.regBtn.SetEnabled(state)
	}
	if a.refreshBtn != nil {
		a.refreshBtn.SetEnabled(state)
	}
	// Кнопку подключения НЕ выключаем: пока идёт подключение, она работает
	// как «Отменить» — человек всегда может передумать, как в Android-версии.
	if a.connectBtn != nil {
		a.connectBtn.SetEnabled(true)
	}
	if b {
		a.mw.SetTitle("JB VPN — загрузка…")
	} else if a.session != nil && a.session.Email != "" {
		a.mw.SetTitle("JB VPN — " + a.session.Email)
	}
}

// connectButtonIdle возвращает большую кнопку в исходное состояние.
func (a *App) connectButtonIdle() {
	if a.connectBtn == nil {
		return
	}
	a.connectBtn.SetOn(false)
	a.connectBtn.SetBusy(false)
}

// connectButtonCancel показывает на большой кнопке «ОТМЕНИТЬ».
func (a *App) connectButtonCancel() {
	if a.connectBtn == nil {
		return
	}
	a.connectBtn.SetOn(false)
	a.connectBtn.SetBusy(true)
}

// ---------- подключение ----------

func (a *App) toggle() {
	// Идёт подключение — кнопка работает как «Отменить».
	if a.connecting.Load() {
		a.cancelConnect()
		return
	}
	if a.core.Running() || a.connected {
		a.disconnect()
		return
	}
	a.connectAsync()
}

// cancelConnect прерывает идущее подключение: сбрасывает намерение, рвёт
// текущую попытку через context, гасит ядро и снимает системный прокси.
func (a *App) cancelConnect() {
	a.wantUp.Store(false)
	a.connectMu.Lock()
	cancel := a.connectCancel
	a.connectMu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.logf("Подключение отменено пользователем")
	a.core.Stop()
	a.clearSystemProxy()
	a.removeTunRoutes()
	a.connecting.Store(false)
	a.connected = false
	a.ui(func() {
		a.setBusy(false)
		a.connectButtonIdle()
		a.setStatus("Не подключено", colMuted)
	})
}

// modeChoices — список режимов работы.
//
// На Windows 7/8/8.1 TUN недоступен (ядро Xray под эти системы собрано без
// встроенного TUN), поэтому там предлагается только прокси — и он же
// выбирается по умолчанию.
func modeChoices() []string {
	if legacyWindows() {
		return []string{"Прокси — браузер и система (127.0.0.1:10808)"}
	}
	return []string{"VPN — весь трафик (TUN)", "Прокси — браузер и система (127.0.0.1:10808)"}
}

func (a *App) mode() string {
	if legacyWindows() {
		return core.ModeProxy
	}
	if a.modeCombo != nil && a.modeCombo.CurrentIndex() == 1 {
		return core.ModeProxy
	}
	return core.ModeTun
}

func (a *App) connectAsync() {
	if a.connecting.Load() {
		return
	}
	// Намерение «быть подключённым» запоминаем до первой сетевой операции:
	// если ядро упадёт сразу после старта, обработчик обрыва должен знать,
	// что автоподъём нужен.
	a.wantUp.Store(true)
	if a.key == nil || a.key.Vless == nil || strings.TrimSpace(*a.key.Vless) == "" {
		a.logf("Нет ключа — запрашиваю у сервера")
		a.refreshAsync(true)
		return
	}
	coreExe := findCore()
	if coreExe == "" {
		a.wantUp.Store(false)
		walk.MsgBox(a.mw, "Ядро не найдено",
			"Рядом с программой отсутствует xray.exe.\nРаспакуйте архив целиком, не переставляя файлы.", walk.MsgBoxIconError)
		return
	}

	mode := a.mode()

	// Раздельное туннелирование работает только на TUN: правила по процессам
	// применяются к трафику, который перехватывает виртуальный адаптер.
	splitOn := a.splitOn()
	if splitOn {
		mode = core.ModeTun
		if findSingBox() == "" {
			a.wantUp.Store(false)
			walk.MsgBox(a.mw, "Нет второго ядра",
				"Для раздельного туннелирования рядом с программой нужен sing-box.exe.\n"+
					"Похоже, архив распакован не полностью — распакуйте его целиком заново.", walk.MsgBoxIconError)
			return
		}
	}

	// TUN требует прав администратора: без них процесс просто не сможет
	// создать виртуальный адаптер. Спрашиваем и перезапускаемся с UAC.
	if mode == core.ModeTun && !isElevated() {
		if walk.MsgBox(a.mw, "Нужны права администратора",
			"Режим VPN (TUN) создаёт виртуальный сетевой адаптер и требует прав администратора.\n\n"+
				"Перезапустить программу с повышением прав?\n"+
				"Либо выберите режим «Прокси» — он работает без администратора.",
			walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
			a.wantUp.Store(false)
			return
		}
		// Мьютекс освобождаем ДО запуска новой копии: иначе повышенный
		// экземпляр увидит «уже запущено» и завершится, а старый закроется —
		// в итоге не остаётся ни одного окна.
		releaseInstance()
		if err := runAsAdmin("--connect"); err != nil {
			// Возвращаем себе право единственного экземпляра, иначе после
			// неудачного UAC программу нельзя будет запустить до перезагрузки.
			_ = singleInstance()
			a.wantUp.Store(false)
			walk.MsgBox(a.mw, "Не удалось перезапуститься",
				"Windows отклонила запуск с правами администратора:\n"+err.Error(), walk.MsgBoxIconError)
			return
		}
		a.quitting = true
		a.mw.Close()
		return
	}

	// Контекст на одну попытку подключения: «Отменить» рвёт её в любой момент —
	// на переборе транспортов, на проверке туннеля, на ожидании ядра.
	ctx, cancel := context.WithCancel(context.Background())
	a.connectMu.Lock()
	a.connectCancel = cancel
	a.connectMu.Unlock()
	a.connecting.Store(true)

	a.setBusy(true)
	a.connectButtonCancel()
	a.logf("Подключение: %s", a.serverName())
	a.setStatus("Подключение…", colWarn)
	a.syncTray()

	a.goSafe("connect", func() {
		defer func() {
			a.connecting.Store(false)
			a.connectMu.Lock()
			a.connectCancel = nil
			a.connectMu.Unlock()
			cancel()
		}()
		// Версия ядра запускает дочерний процесс (до 8 с) — только в фоне,
		// иначе окно замирает на время проверки файла антивирусом.
		a.logf("Ядро: %s", a.core.Version(coreExe))
		if ctx.Err() != nil {
			return
		}
		// Узел выбираем до чтения ссылки: смена узла отдаёт свежий ключ.
		if err := a.ensureNode(ctx); err != nil {
			a.fail(err)
			return
		}
		if a.key == nil || a.key.Vless == nil {
			a.fail(fmt.Errorf("ключ не получен для выбранного узла"))
			return
		}
		v, err := core.ParseVLESS(*a.key.Vless)
		if err != nil {
			a.fail(err)
			return
		}

		variants := a.variantsFor(a.key, v)

		cfgPath := filepath.Join(appDir(), "config.json")
		lastErr := a.tryVariants(ctx, variants, coreExe, cfgPath, mode)

		// Smart Node: узел выбирался по замеру задержки, но замер не гарантирует,
		// что туннель поднимется (узел мог закрыть порт или лечь). В авторежиме
		// пробуем следующий по задержке узел, а не сдаёмся после первого.
		if lastErr != nil && ctx.Err() == nil && a.selectedNodeID() == "" {
			tried := map[string]bool{}
			if a.key != nil {
				tried[a.key.Server] = true
			}
			for attempt := 0; attempt < 2; attempt++ {
				s2, ok := a.nextNode(tried)
				if !ok {
					break
				}
				tried[s2.ID] = true
				if cur := a.currentNodeID(); cur != "" {
					a.setLatency(cur, -1)
				}
				a.logf("Узел не подошёл — пробую %s%s", s2.Name, a.latencyLabel(s2))
				if err := a.switchNode(s2.ID); err != nil {
					a.logf("Переключение не удалось: %v", err)
					continue
				}
				if a.key == nil || a.key.Vless == nil {
					continue
				}
				v2, perr := core.ParseVLESS(*a.key.Vless)
				if perr != nil {
					a.logf("Ссылка нового узла не разобрана: %v", perr)
					continue
				}
				lastErr = a.tryVariants(ctx, a.variantsFor(a.key, v2), coreExe, cfgPath, mode)
				if lastErr == nil || ctx.Err() != nil {
					break
				}
			}
			a.ui(a.refreshServerModel)
		}

		// Если TUN не поднялся (нет прав, занят адаптер, драйвер не встал),
		// не оставляем человека без связи: переключаемся на системный прокси.
		usedProxy := false
		if lastErr != nil && mode == core.ModeTun && ctx.Err() == nil && !splitOn {
			a.logf("Режим VPN не поднялся — переключаюсь на «Прокси» (браузер и система)")
			if err := a.tryVariants(ctx, variants, coreExe, cfgPath, core.ModeProxy); err == nil {
				lastErr = nil
				usedProxy = true
			}
		}
		// Пока поднимали туннель, человек нажал «Отменить»: тихо убираем всё,
		// что успели поднять, и не показываем ошибку подключения.
		if ctx.Err() != nil {
			a.stopCores()
			a.clearSystemProxy()
			a.removeTunRoutes()
			return
		}
		if lastErr != nil {
			// Подключение не удалось: не оставляем в памяти ни одного ядра.
			// Иначе sing-box TUN живёт без Xray, перехватывает DNS и валит
			// интернет во всей системе до следующего «Подключить» — ровно то,
			// что видели в 1.9.9 («dial 127.0.0.1:10809 … refused»).
			a.stopCores()
			a.removeTunRoutes()
			freeTunAdapter("JBVPN")
			if mode == core.ModeProxy || usedProxy {
				a.clearSystemProxy()
			}
			a.fail(fmt.Errorf("не удалось установить туннель: %v", lastErr))
			return
		}

		a.ui(func() {
			a.connecting.Store(false)
			a.setBusy(false)
			a.connected = true
			a.startedAt = time.Now()
			// Счётчик трафика стартует вместе с ядром: Statistics API уже
			// слушает localhost (туннель проверен выше).
			if a.traf != nil {
				a.traf.Start(coreExe)
			}
			a.updateStatus()
			a.connectBtn.SetOn(true)
			a.connectBtn.SetOn(true)
			msg := "Подключено · " + a.serverName()
			if usedProxy {
				msg = "Подключено через прокси · " + a.serverName()
			}
			a.notify("JB VPN", msg)
		})
	})
}

// coreVariant — один транспорт: Reality (основной) или WS/TLS (резерв).
type coreVariant struct {
	name string
	v    *core.VLESS
}

// tryVariants перебирает основной и резервный транспорт в заданном режиме.
//
// Порядок не жёсткий: первым идёт тот транспорт, который поднялся в прошлый
// раз (lastVariant). Если Reality только что оборвался — велика вероятность,
// что его начали резать, и тратить ещё один таймаут на него не нужно:
// сразу пробуем WS/TLS, а Reality остаётся запасным.
// variantsFor собирает список транспортов для ключа: основной VLESS+Reality и
// резервный VLESS+WS+TLS, если сервер его выдал. Резерв спасает, когда
// провайдер режет порт узла.
func (a *App) variantsFor(k *Key, main *core.VLESS) []coreVariant {
	variants := []coreVariant{{"Reality", main}}
	if k == nil || k.VlessWS == nil || strings.TrimSpace(*k.VlessWS) == "" {
		return variants
	}
	if w, err := core.ParseVLESS(*k.VlessWS); err == nil {
		variants = append(variants, coreVariant{"WS/TLS", w})
	} else {
		a.logf("Резервная ссылка не разобрана: %v", err)
	}
	return variants
}

// switchNode меняет узел на сервере и подхватывает свежий ключ.
func (a *App) switchNode(id string) error {
	cfg, err := a.api.SetNode(id)
	if err != nil {
		return err
	}
	if cfg.Key != nil {
		a.key = cfg.Key
	}
	if len(cfg.Servers) > 0 {
		a.servers = cfg.Servers
	}
	return nil
}

func (a *App) tryVariants(ctx context.Context, variants []coreVariant, coreExe, cfgPath, mode string) error {
	order := make([]int, len(variants))
	for i := range variants {
		order[i] = i
	}
	if a.lastVariant > 0 && a.lastVariant < len(variants) {
		order[0], order[a.lastVariant] = order[a.lastVariant], order[0]
	}
	var lastErr error
	for n, idx := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		cand := variants[idx]
		if n > 0 {
			a.logf("Пробую резервный транспорт: %s", cand.name)
		}
		vv := cand.v
		a.logf("Сервер %s:%d · %s · SNI %s", vv.Host, vv.Port, vv.Security, vv.SNI)
		hostIP := core.ResolveHost(vv.Host)
		if hostIP != "" {
			a.logf("Адрес узла: %s → %s", vv.Host, hostIP)
		}
		if err := a.startCore(ctx, coreExe, cfgPath, vv, mode, hostIP); err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return err
			}
			a.logf("%s: %v", cand.name, err)
			continue
		}
		// Ядро стартовало ещё не значит, что трафик идёт: проверяем туннель.
		if err := a.probeTunnel(ctx, mode); err != nil {
			lastErr = err
			if ctx.Err() != nil {
				// В раздельном туннеле одного a.core.Stop() мало: sing-box
				// продолжает держать TUN и перехватывать DNS, но без живого
				// Xray на 10809 резолвинг падает и «нет интернета» во всей
				// системе даже после отмены. Гасим оба ядра и снимаем адаптер.
				a.stopCores()
				a.removeTunRoutes()
				freeTunAdapter("JBVPN")
				return err
			}
			a.logf("%s: туннель не отвечает (%v)", cand.name, err)
			// Та же причина: без остановки sing-box он остаётся сиротой и
			// отравляет DNS на всю машину, пока пользователь не нажмёт
			// «Подключить» снова (в 1.9.9 это дало поток «dial 127.0.0.1:10809:
			// connection refused» и нерабочий интернет).
			a.stopCores()
			a.removeTunRoutes()
			freeTunAdapter("JBVPN")
			continue
		}
		a.lastVariant = idx
		a.logf("Туннель поднят · транспорт %s", cand.name)
		return nil
	}
	return lastErr
}

// reconnectLoop поднимает туннель после обрыва: три попытки с нарастающей
// паузой. Каждая попытка — обычный connectAsync, то есть перебор транспортов
// (сначала тот, что работал, потом резерв). Пользователь может отменить
// процесс кнопкой «Отключить» — тогда wantUp сброшен и цикл выходит.
func (a *App) reconnectLoop() {
	for attempt := 1; attempt <= 3; attempt++ {
		if a.quitting || !a.wantUp.Load() {
			return
		}
		a.logf("Переподключение %d/3 после обрыва", attempt)
		a.ui(func() {
			if a.quitting || !a.wantUp.Load() {
				return
			}
			a.connectAsync()
		})
		// Ждём до 45 с: за это время либо ядро поднялось, либо попытка
		// провалилась и есть смысл пробовать снова.
		ok := false
		for i := 0; i < 45; i++ {
			time.Sleep(time.Second)
			if a.core.Running() {
				ok = true
				break
			}
			if a.quitting || !a.wantUp.Load() {
				return
			}
		}
		if ok {
			return
		}
		time.Sleep(time.Duration(3*attempt) * time.Second)
	}
	a.wantUp.Store(false)
	a.logf("Переподключиться не удалось — проверьте сеть и нажмите «Подключить»")
}

// recoverCore освобождает занятый TUN: снимает зависшие процессы ядра из
// папки программы и удаляет осиротевший адаптер JBVPN.
func (a *App) recoverCore(coreExe string) {
	a.logf("Адаптер занят прошлым запуском — освобождаю TUN и пробую ещё раз")
	a.core.Stop()
	killCoreProcesses(coreExe)
	freeTunAdapter("JBVPN")
}

// startCore пишет конфиг под выбранный транспорт и запускает ядро.
func (a *App) startCore(ctx context.Context, coreExe, cfgPath string, v *core.VLESS, mode, hostIP string) error {
	if a.splitOn() && mode == core.ModeTun {
		return a.startSplit(ctx, coreExe, cfgPath, v, hostIP)
	}
	data, err := core.BuildXray(v, mode, hostIP)
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		return err
	}
	if err := a.checkCached(ctx, coreExe, cfgPath, data, false); err != nil {
		if !looksLikeAlreadyInit(err.Error()) {
			return fmt.Errorf("конфиг отклонён ядром: %v", err)
		}
		a.recoverCore(coreExe)
		if err = a.core.CheckCtx(ctx, coreExe, cfgPath); err != nil {
			return fmt.Errorf("конфиг отклонён ядром: %v", err)
		}
	}

	a.core.Stop()
	if mode == core.ModeProxy {
		if err := setSystemProxy(true, fmt.Sprintf("127.0.0.1:%d", core.ProxyPort)); err != nil {
			a.logf("Не удалось включить системный прокси: %v", err)
		} else {
			a.proxyOn.Store(true)
		}
	}

	// Адаптер TUN мог остаться от предыдущего запуска (в том числе после
	// аварийного завершения): ядро падает с «файл уже существует» или
	// таймаутом ожидания устройства. Здесь же мог остаться живой xray.exe из
	// этой папки — он держит адаптер, поэтому «уже существует» получалось
	// даже при пустом списке адаптеров. Снимаем остатки до первого запуска.
	if mode == core.ModeTun {
		killCoreProcesses(coreExe)
		freeTunAdapter("JBVPN")
	}

	// Затем пробуем снова, давая системе время убрать адаптер, — до трёх заходов.
	startErr := a.core.StartCtx(ctx, coreExe, cfgPath, mode)
	for attempt := 1; startErr != nil && looksLikeAlreadyInit(startErr.Error()) && attempt <= 2; attempt++ {
		// Цикл повторов не должен переживать нажатие «Отменить».
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 1500 * time.Millisecond):
		}
		a.recoverCore(coreExe)
		startErr = a.core.StartCtx(ctx, coreExe, cfgPath, mode)
	}
	if startErr != nil && mode == core.ModeTun {
		// На части машин не ставятся WFP-фильтры — пробуем без них.
		a.logf("TUN не запустился: %v — повтор без фильтров утечек", startErr)
		if data2, e2 := core.BuildXrayOpts(v, mode, hostIP, false); e2 == nil {
			if e3 := os.WriteFile(cfgPath, data2, 0o600); e3 == nil {
				a.core.Stop()
				startErr = a.core.StartCtx(ctx, coreExe, cfgPath, mode)
			}
		}
	}
	if startErr == nil && mode == core.ModeTun {
		// Ядро может не прописать маршрут по умолчанию (нет прав, чужой
		// TAP/VPN, ошибка автоопределения адаптера). Тогда TUN создан, но
		// трафик системы идёт мимо — проверяем и, если нужно, ставим сами.
		a.ensureTunRouting(ctx, hostIP)
		a.tunServerIP = hostIP
	}
	return startErr
}

// ensureTunRouting проверяет, что 0.0.0.0/0 уходит в туннель, и при
// необходимости прокладывает маршруты вручную (нужны права администратора).
func (a *App) ensureTunRouting(ctx context.Context, serverIP string) {
	// Ядро прописывает маршрут не мгновенно: даём ему до ~1,2 с, иначе мы
	// вручную дублировали бы маршрут, который вот-вот появился бы сам.
	for i := 0; i < 8; i++ {
		if tunDefaultRoute() == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
	a.logf("Маршрут по умолчанию не переведён в туннель — настраиваю вручную (сейчас: %s)", defaultRoutesText())
	if err := addTunRoutes(serverIP); err != nil {
		a.logf("Не удалось настроить маршруты TUN: %v (сейчас: %s)", err, defaultRoutesText())
		return
	}
	// Даём Windows применить маршрут, но не виснем, если человек отменил.
	for i := 0; i < 20; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
		if tunDefaultRoute() == nil {
			a.logf("Маршрут по умолчанию переведён в туннель")
			return
		}
	}
	a.logf("Маршрут по умолчанию всё ещё не в туннеле (сейчас: %s)", defaultRoutesText())
}

// checkCached проверяет конфиг ядром один раз за запуск программы.
// Ключ — содержимое конфига и сама сборка ядра: при повторной попытке
// (резервный транспорт, переподключение) проверка пропускается и экономит
// 3–4 секунды из времени подключения.
func (a *App) checkCached(ctx context.Context, exe, cfgPath string, data []byte, singbox bool) error {
	sum := sha256.Sum256(data)
	stamp := ""
	if fi, err := os.Stat(exe); err == nil {
		stamp = fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
	}
	key := fmt.Sprintf("%t|%s|%x|%s", singbox, exe, sum, stamp)
	a.chkMu.Lock()
	ok := a.chkOK[key]
	a.chkMu.Unlock()
	if ok {
		return nil
	}
	var err error
	if singbox {
		err = a.sb.CheckSingBoxCtx(ctx, exe, cfgPath)
	} else {
		err = a.core.CheckCtx(ctx, exe, cfgPath)
	}
	if err != nil {
		return err
	}
	a.chkMu.Lock()
	if a.chkOK == nil {
		a.chkOK = map[string]bool{}
	}
	a.chkOK[key] = true
	a.chkMu.Unlock()
	return nil
}

// probeTunnel проверяет, что трафик реально проходит через туннель
// (а не только что процесс ядра запустился).
func (a *App) probeTunnel(ctx context.Context, mode string) error {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 6 * time.Second}).DialContext,
		TLSHandshakeTimeout: 6 * time.Second,
	}
	// Проверяем именно туннель: запрос идёт через локальный вход ядра.
	// В TUN-режиме проверка «напрямую» бесполезна — она шла мимо туннеля по
	// обычному адаптеру и показывала «поднят», когда TUN вообще не встал.
	if mode == core.ModeProxy {
		if u, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", core.ProxyPort)); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	} else if a.splitOn() {
		// Раздельный туннель: локальный вход принадлежит sing-box.
		if u, err := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", core.SBMixedPort)); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	} else {
		if u, err := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", core.SocksPort)); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	c := &http.Client{Transport: tr, Timeout: 8 * time.Second}

	// Проверяем несколько адресов: один из них может быть недоступен из
	// конкретной сети, и тогда живой туннель выглядел бы «мёртвым».
	probes := []string{
		"https://www.gstatic.com/generate_204",
		"https://cp.cloudflare.com/generate_204",
		"https://ya.ru/",
	}

	deadline := time.Now().Add(15 * time.Second)
	var last error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, u := range probes {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Отмена долбит и по висящему запросу, а не только между ними.
			req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if rerr != nil {
				last = rerr
				continue
			}
			resp, err := c.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				// Любой внятный ответ сервера (< 400) означает, что трафик
				// дошёл: 204/200 и редирект 301/302 одинаково доказывают,
				// что туннель живой. Раньше ya.ru с 302 считался ошибкой.
				if resp.StatusCode > 0 && resp.StatusCode < 400 {
					// Ядро и узел живы — но в режиме VPN этого мало:
					// проверяем, что трафик системы реально идёт в туннель.
					if mode != core.ModeProxy {
						if terr := tunSystemPath(); terr != nil {
							last = terr
							continue
						}
					}
					return nil
				}
				last = fmt.Errorf("%s: код ответа %d", u, resp.StatusCode)
			} else {
				last = fmt.Errorf("%s: %w", u, err)
			}
			if time.Now().After(deadline) {
				break
			}
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if last == nil {
		last = fmt.Errorf("таймаут проверки")
	}
	return last
}

func (a *App) fail(err error) {
	a.logf("Ошибка: %v", err)
	a.ui(func() {
		a.setBusy(false)
		a.connected = false
		a.connectButtonIdle()
		a.setStatus("Не подключено", colDanger)
		a.syncTray()
	})
}

func (a *App) serverName() string {
	if a.key != nil && a.key.ServerName != "" {
		return a.key.ServerName
	}
	return "JB VPN"
}

func (a *App) updateStatus() {
	if !a.connected {
		return
	}
	d := time.Since(a.startedAt).Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	mode := "TUN"
	if a.mode() == core.ModeProxy {
		mode = "прокси 127.0.0.1:10808"
	}
	a.setStatus(fmt.Sprintf("Подключено · %s · %s · %02d:%02d:%02d", a.serverName(), mode, h, m, s), colMint)
	a.updateTraffic()
	a.setInfo("VLESS · " + appVersion)
	a.syncTray()
}

// updateTraffic показывает скорость и объём трафика текущей сессии.
// Счётчики берутся у ядра, поэтому цифры одинаковы в режимах TUN и «прокси».
func (a *App) updateTraffic() {
	if a.hero == nil || a.traf == nil {
		return
	}
	down, up, spdDn, spdUp, known := a.traf.Snapshot()
	if !known {
		a.setFact("Трафик: считаю…")
		return
	}
	a.setFact(fmt.Sprintf("↓ %s   ↑ %s   ·   за сессию ↓ %s, ↑ %s",
		humanSpeed(spdDn), humanSpeed(spdUp), humanBytes(down), humanBytes(up)))
}

func (a *App) disconnect() {
	// Человек отключается сам — автоподъём после обрыва больше не нужен.
	a.wantUp.Store(false)
	// Если в этот момент идёт подключение (кнопка в трее, автозапуск),
	// прерываем его так же, как «Отменить»: иначе ядро поднимется следом.
	if a.connecting.Load() {
		a.connectMu.Lock()
		cancel := a.connectCancel
		a.connectMu.Unlock()
		if cancel != nil {
			cancel()
		}
		a.connecting.Store(false)
	}
	a.setBusy(false)
	was := a.connected
	a.stopCores()
	if a.traf != nil {
		a.traf.Stop()
	}
	// Раньше здесь стояла проверка a.mode(): если TUN не поднялся и программа
	// сама переключилась на прокси, режим оставался «tun» и настройка Windows
	// оставалась включённой — после «Отключить» интернет пропадал.
	a.clearSystemProxy()
	a.removeTunRoutes()
	a.connected = false
	a.connectButtonIdle()
	a.setStatus("Не подключено", colMuted)
	a.setFact("")
	if was {
		a.logf("Отключено")
	}
	a.syncTray()
}

// clearSystemProxy снимает системный прокси, если его включала эта программа.
func (a *App) clearSystemProxy() {
	if !a.proxyOn.Swap(false) {
		return
	}
	if err := setSystemProxy(false, ""); err != nil {
		a.logf("Не удалось выключить системный прокси: %v", err)
		return
	}
	a.logf("Системный прокси выключен")
}

func (a *App) onAutostart() {
	want := a.autostartCB.Checked()
	a.goSafe("autostart", func() {
		if err := setAutostart(want); err != nil {
			a.logf("Автозапуск: %v", err)
		} else if want {
			a.logf("Автозапуск включён (задача планировщика)")
		} else {
			a.logf("Автозапуск выключен")
		}
	})
}

// ticker обновляет таймер сессии.
func (a *App) RunTicker() {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				msg := fmt.Sprintf("panic in ticker: %v\n%s", r, debug.Stack())
				log.Print(msg)
				a.crashLog(msg)
			}
		}()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for range t.C {
			if a.connected {
				a.ui(a.updateStatus)
			}
		}
	}()
}

// ui выполняет обновление интерфейса в потоке окна с перехватом паники.
// В walk любая паника в обработчике сообщения (а обработчики выполняются
// в UI-потоке) завершает процесс БЕЗ окна и без записи в журнал — снаружи
// это выглядит как «открылось и сразу закрылось». Поэтому все обращения к
// виджетам идут через этот помощник.
func (a *App) ui(fn func()) {
	if a.mw == nil || fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("panic при обновлении интерфейса: %v\n%s", r, debug.Stack())
			log.Print(msg)
			a.crashLog(msg)
		}
	}()
	a.mw.Synchronize(func() {
		defer func() {
			if r := recover(); r != nil {
				msg := fmt.Sprintf("panic в UI-потоке: %v\n%s", r, debug.Stack())
				log.Print(msg)
				a.crashLog(msg)
			}
		}()
		fn()
	})
}

// crashLog дописывает подробности сбоя в %LOCALAPPDATA%\JBVPN\crash.log,
// чтобы причину можно было увидеть даже если окно уже закрылось.
func (a *App) crashLog(msg string) {
	f, err := os.OpenFile(filepath.Join(appDir(), "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\n%s\n\n", time.Now().Format(time.RFC3339), msg)
}

// goSafe запускает фоновую операцию с перехватом паники: при сбое процесс
// не падает молча, а пишет стек в crash.log и строку в журнал программы.
func (a *App) goSafe(where string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				msg := fmt.Sprintf("panic in %s: %v\n%s", where, r, debug.Stack())
				log.Print(msg)
				a.crashLog(msg)
				if a.mw != nil {
					a.ui(func() { a.logf("Сбой: %v — подробности в crash.log", r) })
				}
			}
		}()
		fn()
	}()
}
