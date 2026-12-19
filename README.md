# JB VPN — Windows

JB VPN для Windows: production-клиент на Go + Wails (WebView2), сборка установщика NSIS, встроенное ядро Xray. Каталог `src/cmd/jbui` — актуальный клиент; корневой `src` — legacy walk-приложение, в релиз не входит.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.34** — 19.12.2026

- Установщик: `JBVPN-Setup-1.11.34.exe` — единственный установочный файл, 25,219,044 байта
- SHA-256 установщика: `8886A789C46EF726F4C09397BC4FBBCDFD258B47946ED043034A03769C3BD98F`
- **1.11.34 — исправлен доступ в интернет на проблемных ПК (DNS/DoH).** Сертификат `cloudflare-dns.com` выпущен SSL.com TLS Issuing ECC CA R2, корня которого (SSL.com TLS ECC Root CA 2022) нет в системном хранилище старой/необновлённой Windows: `sing-box` отклонял DoH с `x509: certificate signed by unknown authority`, DNS не работал и VPN подключался без интернета. Теперь в TLS DoH-резолвера явно передаются корневые сертификаты (`dohRootCAs`), полная проверка сертификата сохранена, а интернет работает во всех режимах — TUN, Прокси и Mixed.
- **Из 1.11.33 сохранено:** стабильные TUN/Mixed на слабых ПК (снижена нагрузка анимации WebView2 на CPU, приоритет ядер `xray`/`sing-box`, очистка маршрутов/прокси и осиротевших ядер, ожидание TUN до 35 с); заметные кнопки TUN / Прокси / Mixed с градиентом и неоновым свечением активной, переключение режима при активном подключении; «Тест соединения» и замер скорости через отдельный порт `127.0.0.1:10821` строго через VPN-узел.
- 5 активных локаций: Амстердам, Хельсинки, Бухарест, Франкфурт, Прага; Лондон и США (Финикс) — в резерве. VLESS/Reality, Hysteria2, WS+TLS fallback, OpenVPN, SSTP и L2TP/IPsec; тёмная и «Ледяная» темы, раздельный туннель, диагностика без Telegram.
- Скачать: [последний релиз](https://github.com/StyleJB/JBVPN-Windows/releases/latest) или [jbvpn.ru/download.html](https://jbvpn.ru/download.html).

## Состав

- `src/cmd/jbui` — актуальный Wails-клиент и его production-frontend (`frontend/dist`: `index.html`, `app.js`, шрифты)
- `src/internal` — общее ядро, precheck, powerart
- `src` (корень) — legacy walk-клиент; **не собирать для релиза**
- `ui` — дизайн-превью, не production-интерфейс
- `installer` — NSIS-сборка (`-DONLY64`)
- `release-1.11.34.md` — описание текущего релиза
- `release-1.11.33.md`, `release-1.11.32.md`, `release-1.11.30.md`, `release-1.11.29.md`, `release-1.11.25.md`, `release-1.11.24.md`, `release-1.11.23.md` — предыдущие релизы
- `docs/BUILD-WINDOWS.md` — проверенная инструкция сборки 1.11.26
- `docs/BRAND-ANIMATION.md` — официальный стиль щита и анимации

## Сборка

Требуются Go 1.22, Wails 2.10.1, `goversioninfo` и NSIS. Точные команды — в `docs/BUILD-WINDOWS.md`. Нельзя передавать `-manifest` в `goversioninfo` (шаблон `{{.Name}}` не подставляется и приложение падает с side-by-side) и нельзя оставлять `rsrc.syso` при `wails build`.

## Секреты

В репозитории нет ключей, паролей и баз: только код и конфиги-шаблоны. Рабочие значения хранятся вне git — в `.env` на сервере (шаблон ключей — `.env.example`).
