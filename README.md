# JB VPN — Windows

JB VPN для Windows: production-клиент на Go + Wails (WebView2), сборка установщика NSIS, встроенное ядро Xray. Каталог `src/cmd/jbui` — актуальный клиент; корневой `src` — legacy walk-приложение, в релиз не входит.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.27** — 12.12.2026

- Установщик: `JBVPN-Setup-1.11.27.exe` — единственный установочный файл
- SHA-256 установщика: `cdb029843b38694f136a70ab3405758f7c1bb483708810a6ce6efc7ecc57cb8e`
- Понятная ошибка занятого слота: клиент пишет, что нужно отвязать устройство в кабинете → «Устройства».
- Кнопка «Проверить» в настройках сверяет версию и открывает страницу загрузки, если есть новая.
- Новый экран «Диагностика»: версия, аккаунт, режим, узел, ошибка, состояние ядер/TUN/портов, хвост лога; сохранение файла, копирование, отправка в поддержку/на почту.
- Проверено: Proxy ~2 с, Mixed/TUN ~10 с, 8 параллельных скачиваний без падений.

Скачать: [последний релиз](https://github.com/StyleJB/JBVPN-Windows/releases/latest) или [jbvpn.online/download.html](https://jbvpn.online/download.html).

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
