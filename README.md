# JB VPN — Windows

JB VPN для Windows: production-клиент на Go + Wails (WebView2), сборка установщика NSIS, встроенное ядро Xray. Каталог `src/cmd/jbui` — актуальный клиент; корневой `src` — legacy walk-приложение, в релиз не входит.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.24** — 10.12.2026

- Установщик: `JBVPN-Setup-1.11.24.exe` — единственный установочный файл
- SHA-256 установщика: `744771aba71357da9c2a1f834b5ed370facaee2d7abccdd799b4de610b5b4236`
- В 1.11.24 восстановлен нормальный интерфейс 1.11.21 (Wails: орб, боковая панель, узлы, настройки); ошибочная native/walk-сборка 1.11.23 больше не поставляется. Fallback-домены `jbvpn.online` и `art.jbvpn.ru` сохранены.

Скачать: [последний релиз](https://github.com/StyleJB/JBVPN-Windows/releases/latest) или [jbvpn.online/download.html](https://jbvpn.online/download.html).

## Состав

- `src/cmd/jbui` — актуальный Wails-клиент и его production-frontend (`frontend/dist`: `index.html`, `app.js`, шрифты)
- `src/internal` — общее ядро, precheck, powerart
- `src` (корень) — legacy walk-клиент; **не собирать для релиза**
- `ui` — дизайн-превью, не production-интерфейс
- `installer` — NSIS-сборка (`-DONLY64`)
- `release-1.11.24.md` — описание текущего релиза
- `release-1.11.23.md`, `release-1.11.22.md`, `release-1.11.21.md` — предыдущие релизы
- `docs/BUILD-WINDOWS.md` — проверенная инструкция сборки 1.11.24
- `docs/BRAND-ANIMATION.md` — официальный стиль щита и анимации

## Сборка

Требуются Go 1.22, Wails 2.10.1, `goversioninfo` и NSIS. Точные команды — в `docs/BUILD-WINDOWS.md`. Нельзя передавать `-manifest` в `goversioninfo` (шаблон `{{.Name}}` не подставляется и приложение падает с side-by-side) и нельзя оставлять `rsrc.syso` при `wails build`.

## Секреты

В репозитории нет ключей, паролей и баз: только код и конфиги-шаблоны. Рабочие значения хранятся вне git — в `.env` на сервере (шаблон ключей — `.env.example`).
