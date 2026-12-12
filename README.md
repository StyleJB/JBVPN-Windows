# JB VPN — Windows

JB VPN для Windows: production-клиент на Go + Wails (WebView2), сборка установщика NSIS, встроенное ядро Xray. Каталог `src/cmd/jbui` — актуальный клиент; корневой `src` — legacy walk-приложение, в релиз не входит.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.28** — 12.12.2026

- Установщик: `JBVPN-Setup-1.11.28.exe` — единственный установочный файл, 25 055 251 байт
- SHA-256 установщика: `2EDC44B4872F0C56B856FF654DB97689B066EAA68E3AC1A133907305E18C7AD8`
- Авто-выбор быстрейшей локации при запуске и автоматическое переключение при сбое через Xray `observatory` + `balancer leastPing`.
- TUN и sing-box не пересоздаются при смене локации; все IP узлов исключены из маршрутов TUN.
- Настройки авто-режима: `autoServer`, `autoFailover`, `probeIntervalSec`, `probeTimeoutSec`, `switchAfterFails`.
- Ручной выбор локации сохраняется и выключает авто-режим до нажатия карточки «Авто».
- Диагностика: кнопка «Отправить в поддержку» отправляет полный отчёт на сервер JB VPN без Telegram; пользователь видит обезличенную копию без IP, ссылок и ключей.
- Кнопка «Отключить» подсвечивается при активном VPN, «Собрать» в диагностике — постоянно заметна.
- Xray и sing-box стартуют последовательно и безопасно; проверка туннеля идёт быстрым SOCKS5-рукопожатием; журнал ротируется после 8 МБ.
- Исправлен старт TUN после установки: запас ожидания xray/sing-box увеличен, «призрачное» имя Wintun больше не блокирует создание адаптера.
- Диагностика показывает авто-режим, число транспортов и последнюю ошибку.
- Скачать: [последний релиз](https://github.com/StyleJB/JBVPN-Windows/releases/latest) или [jbvpn.online/download.html](https://jbvpn.online/download.html).

## Состав

- `src/cmd/jbui` — актуальный Wails-клиент и его production-frontend (`frontend/dist`: `index.html`, `app.js`, шрифты)
- `src/internal` — общее ядро, precheck, powerart
- `src` (корень) — legacy walk-клиент; **не собирать для релиза**
- `ui` — дизайн-превью, не production-интерфейс
- `installer` — NSIS-сборка (`-DONLY64`)
- `release-1.11.26.md` — описание текущего релиза
- `release-1.11.25.md`, `release-1.11.24.md`, `release-1.11.23.md` — предыдущие релизы
- `docs/BUILD-WINDOWS.md` — проверенная инструкция сборки 1.11.26
- `docs/BRAND-ANIMATION.md` — официальный стиль щита и анимации

## Сборка

Требуются Go 1.22, Wails 2.10.1, `goversioninfo` и NSIS. Точные команды — в `docs/BUILD-WINDOWS.md`. Нельзя передавать `-manifest` в `goversioninfo` (шаблон `{{.Name}}` не подставляется и приложение падает с side-by-side) и нельзя оставлять `rsrc.syso` при `wails build`.

## Секреты

В репозитории нет ключей, паролей и баз: только код и конфиги-шаблоны. Рабочие значения хранятся вне git — в `.env` на сервере (шаблон ключей — `.env.example`).
