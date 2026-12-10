# Сборка Windows-клиента (production, Wails)

Актуальный клиент — `src/cmd/jbui`. Корневой `src` — legacy walk-приложение, в релиз не входит.

## Требования

- Go 1.22: `C:\jb\gotool\go`
- `GOPATH`: `C:\jb\gopath`
- Wails CLI 2.10.1: `C:\jb\gopath\bin\wails.exe`
- `goversioninfo`: `C:\jb\gopath\bin\goversioninfo.exe`
- NSIS 3.10: `C:\jb\nsis\nsis-3.10\makensis.exe`

## Важно: два известных падения

1. **`goversioninfo -manifest` нельзя использовать.** `build/windows/wails.exe.manifest` — шаблон Wails с `{{.Name}}`; `goversioninfo` вставляет его буквально, и exe падает с `side-by-side configuration is incorrect`. Манифест в `rsrc.syso` не включать.
2. **`wails build` при наличии `rsrc.syso` падает** (`too many .rsrc sections` или side-by-side у временного `wailsbindings.exe`). Поэтому версию/resources добавляем отдельным `go build`, а не через Wails CLI с уже готовым `.syso`.

## Production-frontend

В `src/cmd/jbui/frontend/dist` должны лежать:

- `index.html` — интерфейс 1.11.21 (орб, боковая панель);
- `app.js` — слой вызовов Go-бэкенда;
- `fonts/inter-400.ttf` … `inter-700.ttf`.

Не заменять их на `ui/index.html` (это дизайн-макет без вызовов `window.go`) и не добавлять `assets/shield.png` из ошибочной 1.11.22.

## Команды

```powershell
$env:GOROOT = "C:\jb\gotool\go"
$env:GOPATH = "C:\jb\gopath"
$env:Path   = "C:\jb\gotool\go\bin;C:\jb\gopath\bin;" + $env:Path
Set-Location src\cmd\jbui

# 1. Версия и иконка (без -manifest!)
goversioninfo -64 -o rsrc.syso -icon build\windows\icon.ico versioninfo.json

# 2. Сборка GUI-приложения с тегами Wails
go build -tags "desktop,production" -trimpath -ldflags "-H=windowsgui -w -s" -o build\bin\JBVPN.exe .
```

Если используется `wails build`, то только **без** `rsrc.syso` в каталоге; затем версию можно добавить повторным `go build` с `rsrc.syso` (как выше). `-skipbindings` не использовать.

## Установщик

```powershell
Set-Location installer
& "C:\jb\nsis\nsis-3.10\makensis.exe" -DONLY64 setup-win.nsi
```

`-DONLY64` обязателен: 32-битного payload и `xray7.exe` в 1.11.x нет.

Результат: `C:\jb\JBWin\dist\JBVPN-Setup-<version>.exe`.

## Проверка перед публикацией

```powershell
(Get-Item build\bin\JBVPN.exe).VersionInfo | Format-List FileVersion,ProductVersion,FileDescription
# FileVersion/ProductVersion = 1.11.24

$a = [Text.Encoding]::ASCII.GetString([IO.File]::ReadAllBytes("build\bin\JBVPN.exe"))
$a.Contains("Wails")       # True
$a.Contains("lxn/walk")    # False
$a.Contains("orb-wrap")    # True
$a.Contains("shield.png")  # False
```

Затем: запуск, вход, список узлов, окно «JB VPN», версия 1.11.24 в интерфейсе.

## Публикация

- Установщик: `/var/www/jbvpn.ru/download/JBVPN-Setup-<version>.exe` на `.11` (185/62 и остальные зеркала проксируют раздачу).
- `download/latest.json`: version, url, size, md5, sha256, notes.
- `download.html` и `index.html`: ссылки, версия, размер, блок «Что нового».
