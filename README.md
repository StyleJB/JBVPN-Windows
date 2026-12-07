# JB VPN — Windows

JB VPN для Windows: клиент на Go + walk, сборка установщика NSIS, встроенное ядро Xray.

Репозиторий организации [StyleJB](https://github.com/StyleJB). Source-available: код открыт для проверки безопасности. См. [LICENSE](LICENSE) и [SECURITY.md](SECURITY.md).

## Актуальная версия

**1.11.21** — 06.12.2026

- Установщик: `JBVPN-Setup-1.11.21.exe` — единственный установочный файл
- SHA-256 установщика: `0997ff6efacfaaa5844303b74576f0a43fc1d0360399ba0ceb5a2a675d9f4fe9`

Скачать: [последний релиз](https://github.com/StyleJB/windows/releases/latest) или [jbvpn.ru/download.html](https://jbvpn.ru/download.html).

## Состав

- `src` — исходники клиента и ядра
- `ui` — интерфейс
- `installer` — NSIS-сборка
- `release-1.11.21.md` — описание текущего релиза
- `release-1.11.20.md`, `release-1.11.19.md` — предыдущие релизы
- `Отчёт-*.md` — история версий

## Сборка

Требуются Go, Node.js, Wails и NSIS. Подробности — в `installer/` и `src/README.txt`.

## Секреты

В репозитории нет ключей, паролей и баз: только код и конфиги-шаблоны. Рабочие значения хранятся вне git — в `.env` на сервере (шаблон ключей — `.env.example`).
