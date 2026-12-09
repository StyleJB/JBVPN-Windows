# JB VPN — Windows

JB VPN для Windows: клиент на Go + walk, сборка установщика NSIS, встроенное ядро Xray.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.23** — 09.12.2026

- Установщик: `JBVPN-Setup-1.11.23.exe` — единственный установочный файл
- SHA-256 установщика: `87d7dad6a860ffb79a8cd6f8285143fcdbea917a091e0021ae4b4b9d360ba084`

Скачать: [последний релиз](https://github.com/StyleJB/JBVPN-Windows/releases/latest) или [jbvpn.online/download.html](https://jbvpn.online/download.html).

## Состав

- `src` — исходники клиента и ядра
- `ui` — интерфейс
- `installer` — NSIS-сборка
- `release-1.11.23.md` — описание текущего релиза
- `release-1.11.22.md`, `release-1.11.21.md`, `release-1.11.20.md`, `release-1.11.19.md` — предыдущие релизы
- `docs/BRAND-ANIMATION.md` — официальный стиль щита и анимации

## Сборка

Требуются Go, Node.js, Wails и NSIS. Подробности — в `installer/` и `src/README.txt`.

## Секреты

В репозитории нет ключей, паролей и баз: только код и конфиги-шаблоны. Рабочие значения хранятся вне git — в `.env` на сервере (шаблон ключей — `.env.example`).
