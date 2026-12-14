Unicode true

!include "MUI2.nsh"
!include "x64.nsh"
!include "nsDialogs.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"
!include "WinVer.nsh"

!define APPNAME     "JB VPN"
!define APPEXE      "JBVPN.exe"
!define CHECKEXE    "JBVPN-Check.exe"
!define LAUNCHEREXE "JBVPN-Launch.exe"
!define VERSION     "1.11.29"
!define PUBLISHER   "JB VPN"
!define SITE        "https://jbvpn.ru"
!define UNKEY       "Software\Microsoft\Windows\CurrentVersion\Uninstall\JBVPN"
!define PAYLOAD64   "${__FILEDIR__}\..\dist\payload64"
!define PAYLOAD32   "${__FILEDIR__}\..\dist\payload32"

Name "${APPNAME}"
OutFile "${__FILEDIR__}\..\dist\JBVPN-Setup-${VERSION}.exe"
InstallDir "$PROGRAMFILES64\JB VPN"
InstallDirRegKey HKLM "${UNKEY}" "InstallLocation"
RequestExecutionLevel admin
SetCompressor /SOLID lzma
SetCompressorDictSize 32
XPStyle on

VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName"     "${APPNAME}"
VIAddVersionKey "FileDescription" "Установщик JB VPN"
VIAddVersionKey "FileVersion"     "${VERSION}"
VIAddVersionKey "ProductVersion"  "${VERSION}"
VIAddVersionKey "LegalCopyright"  "${PUBLISHER}"
VIAddVersionKey "CompanyName"     "${PUBLISHER}"

Var ArchPage
Var Radio64
Var Radio32
Var Arch
Var Is64OS
Var InfoLabel

!define MUI_ICON   "${PAYLOAD64}\app.ico"
!define MUI_UNICON "${PAYLOAD64}\app.ico"
!define MUI_ABORTWARNING

!define MUI_WELCOMEPAGE_TITLE "Установка ${APPNAME}"
!define MUI_WELCOMEPAGE_TEXT "Этот мастер установит ${APPNAME} — VPN-клиент на ядре Xray (VLESS + Reality).$\r$\n$\r$\nНа следующем шаге выберите разрядность: 64- или 32-битную. Один и тот же установщик подходит для обеих версий Windows и поддерживает Windows 10 и 11."

!insertmacro MUI_PAGE_WELCOME
; 1.11.x ставится только на x64 (Wails/WebView2). Ключ -DONLY64 собирает
; такой установщик без страницы разрядности и без 32-битных файлов
; (иначе архив раздувается вдвое — так собран 1.11.10).
!ifndef ONLY64
Page custom ArchPageCreate ArchPageLeave
!endif
!insertmacro MUI_PAGE_INSTFILES

!define MUI_FINISHPAGE_RUN "$INSTDIR\${CHECKEXE}"
!define MUI_FINISHPAGE_RUN_TEXT "Проверить совместимость и запустить ${APPNAME}"
!define MUI_FINISHPAGE_TEXT "${APPNAME} установлен. Откроется окно проверки: оно покажет версию и разрядность вашей Windows и сразу скажет, что помешает запуску (если что-то мешает). Дальше — кнопка «Запустить ${APPNAME}»."
!define MUI_FINISHPAGE_LINK "Сайт и личный кабинет"
!define MUI_FINISHPAGE_LINK_LOCATION "${SITE}"
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "Russian"

Function .onInit
  ; Wails/Go 1.22 требуют Windows 10 или новее. Старые системы клиент не запустят.
  ReadRegStr $0 HKLM "SOFTWARE\Microsoft\Windows NT\CurrentVersion" "CurrentBuild"
  ${If} $0 == ""
    StrCpy $0 "0"
  ${EndIf}
  ${If} $0 < 10240
    MessageBox MB_ICONSTOP|MB_OK "JB VPN требует Windows 10 или новее.$\r$\n$\r$\nWindows 7/8/8.1 не поддерживаются: клиент не запустится."
    Quit
  ${EndIf}
  ${If} ${RunningX64}
    StrCpy $Is64OS "1"
    SetRegView 64
    StrCpy $Arch "64"
  ${Else}
    StrCpy $Is64OS "0"
    SetRegView 32
    StrCpy $Arch "32"
  ${EndIf}
!ifdef ONLY64
  StrCpy $Arch "64"
!endif
FunctionEnd

Function ArchPageCreate
  nsDialogs::Create 1018
  Pop $ArchPage
  ${If} $ArchPage == error
    Abort
  ${EndIf}

  ${NSD_CreateLabel} 0 0 100% 20u "Выберите, какую версию программы установить:"
  Pop $0

  ${NSD_CreateRadioButton} 5u 26u 100% 14u "64-разрядная — для Windows 10/11 x64"
  Pop $Radio64

  ${NSD_CreateRadioButton} 5u 46u 100% 14u "32-разрядная — для Windows 10 x86"
  Pop $Radio32

  ${NSD_CreateLabel} 5u 72u 100% 34u ""
  Pop $InfoLabel

  ${If} $Is64OS == "1"
    ${NSD_Check} $Radio64
    ${NSD_SetText} $InfoLabel "На этом компьютере 64-разрядная Windows — рекомендуется первый вариант.$\r$\nОбе версии работают одинаково; 32-битную ставьте, только если нужна совместимость со старыми программами."
  ${Else}
    ${NSD_Check} $Radio32
    EnableWindow $Radio64 0
    ${NSD_SetText} $InfoLabel "На этом компьютере 32-разрядная Windows — доступна только 32-битная версия."
  ${EndIf}

  nsDialogs::Show
FunctionEnd

Function ArchPageLeave
  ${NSD_GetState} $Radio64 $0
  ; Пользовательский путь установки не затираем: подменяем только стандартный,
  ; иначе апгрейд в другую папку создавал бы второй экземпляр программы.
  ${If} $INSTDIR == "$PROGRAMFILES64\JB VPN"
  ${OrIf} $INSTDIR == "$PROGRAMFILES32\JB VPN"
  ${OrIf} $INSTDIR == "$PROGRAMFILES\JB VPN"
    ${If} $0 == ${BST_CHECKED}
      StrCpy $INSTDIR "$PROGRAMFILES64\JB VPN"
    ${Else}
      StrCpy $INSTDIR "$PROGRAMFILES32\JB VPN"
    ${EndIf}
  ${EndIf}
  ${If} $0 == ${BST_CHECKED}
    StrCpy $Arch "64"
  ${Else}
    StrCpy $Arch "32"
  ${EndIf}
FunctionEnd

Section "JB VPN" SecMain
  ; Закрываем запущенный клиент и ядро, иначе файлы заняты и запись падает.
  nsExec::Exec 'taskkill /f /im ${APPEXE}'
  Pop $0
  nsExec::Exec 'taskkill /f /im xray.exe'
  Pop $0
  nsExec::Exec 'taskkill /f /im sing-box.exe'
  Pop $0
  Sleep 800

  SetOutPath "$INSTDIR"
  ; Если файл всё же занят (антивирус, чужой сеанс, не закрывшийся процесс) —
  ; сообщаем понятным текстом вместо системной ошибки записи.
  ${If} ${FileExists} "$INSTDIR\${APPEXE}"
    ClearErrors
    FileOpen $9 "$INSTDIR\${APPEXE}" a
    ${If} ${Errors}
      MessageBox MB_ICONSTOP|MB_OK "Файлы JB VPN заняты другим процессом.$\r$\n$\r$\nЗакройте JB VPN (и его значок в трее), при необходимости перезагрузите компьютер и запустите установщик снова.$\r$\n$\r$\nЕсли стоит антивирус, добавьте папку установки в исключения."
      Abort
    ${EndIf}
    FileClose $9
  ${EndIf}
  ; Старый файл мог остаться от предыдущей версии — удаляем.
  Delete "$INSTDIR\${APPEXE}"
  Delete "$INSTDIR\xray.exe"
  Delete "$INSTDIR\xray7.exe"
  Delete "$INSTDIR\wintun.dll"
  Delete "$INSTDIR\sing-box.exe"
  ${If} $Arch == "64"
    File "/oname=${APPEXE}" "${PAYLOAD64}\JBVPN.exe"
    File "/oname=xray.exe"  "${PAYLOAD64}\xray.exe"
!ifndef ONLY64
    ; xray7.exe — ядро для Windows 7/8 из старой сборки; Wails-клиенту оно
    ; не нужно, поэтому в установщик 1.11.x не идёт (экономит ~8 МБ).
    File "/oname=xray7.exe" "${PAYLOAD64}\xray7.exe"
!endif
    File "/oname=wintun.dll" "${PAYLOAD64}\wintun.dll"
    File "/oname=geoip.dat" "${PAYLOAD64}\geoip.dat"
    File "/oname=geosite.dat" "${PAYLOAD64}\geosite.dat"
    ; sing-box — второе ядро: перехват TUN и правила по приложениям для
    ; раздельного туннелирования. На 64-битной Windows он и нужен; на 32-битной
    ; разделение недоступно и файл не ставим.
    File "/oname=sing-box.exe" "${PAYLOAD64}\sing-box.exe"
    File "/oname=${CHECKEXE}" "${PAYLOAD64}\${CHECKEXE}"
    File "/oname=${LAUNCHEREXE}" "${PAYLOAD64}\${LAUNCHEREXE}"
    File "/oname=register-tasks.ps1" "${PAYLOAD64}\register-tasks.ps1"
    File "/oname=unregister-tasks.ps1" "${PAYLOAD64}\unregister-tasks.ps1"
  ${Else}
!ifndef ONLY64
    File "/oname=${APPEXE}" "${PAYLOAD32}\JBVPN.exe"
    File "/oname=xray.exe"  "${PAYLOAD32}\xray.exe"
    File "/oname=xray7.exe" "${PAYLOAD32}\xray7.exe"
    File "/oname=wintun.dll" "${PAYLOAD32}\wintun.dll"
    File "/oname=geoip.dat" "${PAYLOAD32}\geoip.dat"
    File "/oname=geosite.dat" "${PAYLOAD32}\geosite.dat"
    File "/oname=${CHECKEXE}" "${PAYLOAD32}\${CHECKEXE}"
!endif
  ${EndIf}
  File "/oname=app.ico"     "${PAYLOAD64}\app.ico"
  File "/oname=README.txt"  "${PAYLOAD64}\README.txt"
  File "/oname=LICENSE-xray.txt" "${PAYLOAD64}\LICENSE"
  File "/oname=LICENSE-wintun.txt" "${PAYLOAD64}\LICENSE-wintun.txt"
  File "/oname=LICENSE-sing-box.txt" "${PAYLOAD64}\LICENSE-sing-box.txt"

  ; Снимаем метку «скачано из интернета» (Zone.Identifier) со всех exe/dll.
  ; Без этого Windows 7/10 на свежей установке отвечает «Не удалось открыть
  ; файл» на JBVPN-Check.exe, а Defender иногда отправляет ядра в карантин.
  nsExec::ExecToLog 'powershell -NoProfile -NonInteractive -Command "Get-ChildItem -LiteralPath $\"$INSTDIR$\" -File -ErrorAction SilentlyContinue | Unblock-File"'
  Pop $0

  WriteUninstaller "$INSTDIR\uninstall.exe"

  CreateDirectory "$SMPROGRAMS\${APPNAME}"
  CreateShortCut "$SMPROGRAMS\${APPNAME}\${APPNAME}.lnk" "$INSTDIR\${LAUNCHEREXE}" "" "$INSTDIR\app.ico" 0
  CreateShortCut "$SMPROGRAMS\${APPNAME}\Проверка совместимости.lnk" "$INSTDIR\${CHECKEXE}" "" "$INSTDIR\app.ico" 0
  CreateShortCut "$SMPROGRAMS\${APPNAME}\Удалить ${APPNAME}.lnk" "$INSTDIR\uninstall.exe"
  CreateShortCut "$DESKTOP\${APPNAME}.lnk" "$INSTDIR\${LAUNCHEREXE}" "" "$INSTDIR\app.ico" 0

  WriteRegStr HKLM "${UNKEY}" "DisplayName"     "${APPNAME}"
  WriteRegStr HKLM "${UNKEY}" "DisplayVersion"  "${VERSION}"
  WriteRegStr HKLM "${UNKEY}" "Publisher"       "${PUBLISHER}"
  WriteRegStr HKLM "${UNKEY}" "DisplayIcon"     "$INSTDIR\${APPEXE}"
  WriteRegStr HKLM "${UNKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNKEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKLM "${UNKEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegStr HKLM "${UNKEY}" "URLInfoAbout"    "${SITE}"
  WriteRegDWORD HKLM "${UNKEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNKEY}" "NoRepair" 1
  WriteRegStr HKLM "${UNKEY}" "Arch" "$Arch"

  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKLM "${UNKEY}" "EstimatedSize" "$0"

  ; Задачи Планировщика: ручной запуск и автозапуск с Highest, без UAC.
  nsExec::ExecToLog 'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$INSTDIR\register-tasks.ps1" -ExePath "$INSTDIR\${APPEXE}"'
  Pop $0
SectionEnd

Section "Uninstall"
  nsExec::ExecToLog 'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$INSTDIR\unregister-tasks.ps1"'
  Pop $0
  nsExec::Exec 'taskkill /f /im ${APPEXE}'
  Pop $0
  nsExec::Exec 'taskkill /f /im xray.exe'
  Pop $0
  nsExec::Exec 'taskkill /f /im sing-box.exe'
  Pop $0
  Sleep 500

  Delete "$INSTDIR\${APPEXE}"
  Delete "$INSTDIR\${LAUNCHEREXE}"
  Delete "$INSTDIR\register-tasks.ps1"
  Delete "$INSTDIR\unregister-tasks.ps1"
  Delete "$INSTDIR\xray.exe"
  Delete "$INSTDIR\xray7.exe"
  Delete "$INSTDIR\wintun.dll"
  Delete "$INSTDIR\sing-box.exe"
  Delete "$INSTDIR\LICENSE-sing-box.txt"
  Delete "$INSTDIR\${CHECKEXE}"
  Delete "$INSTDIR\check.txt"
  Delete "$INSTDIR\geoip.dat"
  Delete "$INSTDIR\geosite.dat"
  Delete "$INSTDIR\app.ico"
  Delete "$INSTDIR\README.txt"
  Delete "$INSTDIR\LICENSE-xray.txt"
  Delete "$INSTDIR\LICENSE-wintun.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"

  Delete "$SMPROGRAMS\${APPNAME}\${APPNAME}.lnk"
  Delete "$SMPROGRAMS\${APPNAME}\Проверка совместимости.lnk"
  Delete "$SMPROGRAMS\${APPNAME}\Удалить ${APPNAME}.lnk"
  RMDir "$SMPROGRAMS\${APPNAME}"
  Delete "$DESKTOP\${APPNAME}.lnk"

  DeleteRegKey HKLM "${UNKEY}"
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "JBVPN"

  ; Если остался наш системный прокси (удаление при активном подключении),
  ; снимаем его. Чужой прокси/корпоративные настройки не трогаем.
  ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Internet Settings" "ProxyServer"
  ${If} $0 == "127.0.0.1:10808"
    WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Internet Settings" "ProxyEnable" 0
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Internet Settings" "ProxyServer"
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Internet Settings" "ProxyOverride"
  ${EndIf}
SectionEnd

Function un.onInit
  ${If} ${RunningX64}
    SetRegView 64
  ${EndIf}
FunctionEnd

