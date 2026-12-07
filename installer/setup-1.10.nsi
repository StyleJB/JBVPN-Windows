Unicode true

; JB VPN 1.10 — установщик новой оболочки (Wails + WebView2).
; Отличия от 1.9.x: только 64-бит, только Windows 10/11, без выбора разрядности,
; с проверкой и онлайн-установкой WebView2 Runtime.

!include "MUI2.nsh"
!include "x64.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"

!define APPNAME   "JB VPN"
!define APPEXE    "JBVPN.exe"
!define VERSION   "1.11.10"
!define PUBLISHER "JB VPN"
!define SITE      "https://jbvpn.ru"
!define UNKEY     "Software\Microsoft\Windows\CurrentVersion\Uninstall\JBVPN"
; Пути считаются от каталога этого .nsi (makensis переходит в него).
!ifndef PAYLOAD
  !define PAYLOAD "../dist/payload64"
!endif
!define WVPATH    "SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

Name "${APPNAME}"
OutFile "../dist/JBVPN-Setup-${VERSION}.exe"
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

!define MUI_ICON   "../src/app.ico"
!define MUI_UNICON "../src/app.ico"
!define MUI_ABORTWARNING

!define MUI_WELCOMEPAGE_TITLE "Установка ${APPNAME}"
!define MUI_WELCOMEPAGE_TEXT "Мастер установит ${APPNAME} — VPN-клиент с новым интерфейсом (технология WebView2).$\r$\n$\r$\nНужна 64-разрядная Windows 10 или 11. Компонент WebView2 обычно уже есть в системе; если его нет, установщик скачает и поставит его сам."

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES

!define MUI_FINISHPAGE_RUN "$INSTDIR\${APPEXE}"
!define MUI_FINISHPAGE_RUN_TEXT "Запустить ${APPNAME}"
!define MUI_FINISHPAGE_TEXT "${APPNAME} ${VERSION} установлен.$\r$\n$\r$\nЕсли вы уже входили в клиент 1.9.x, вход сохранится — отдельно авторизоваться не нужно."
!define MUI_FINISHPAGE_LINK "Сайт и личный кабинет"
!define MUI_FINISHPAGE_LINK_LOCATION "${SITE}"
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "Russian"

Var WV2

!macro CheckWebView2
  StrCpy $WV2 "0"
  SetRegView 64
  ReadRegStr $0 HKLM "${WVPATH}" "pv"
  ReadRegStr $1 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}" "pv"
  ReadRegStr $2 HKCU "Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}" "pv"
  ${If} $0 != ""
    StrCpy $WV2 "1"
  ${ElseIf} $1 != ""
    StrCpy $WV2 "1"
  ${ElseIf} $2 != ""
    StrCpy $WV2 "1"
  ${EndIf}
!macroend

Function .onInit
  ReadRegStr $0 HKLM "SOFTWARE\Microsoft\Windows NT\CurrentVersion" "CurrentBuild"
  ${If} $0 == ""
    StrCpy $0 "0"
  ${EndIf}
  ${If} $0 < 10240
    MessageBox MB_ICONSTOP|MB_OK "JB VPN ${VERSION} работает только на Windows 10 и 11 (64-разрядной).$\r$\n$\r$\nНа Windows 7, 8 и 8.1 новый интерфейс не запускается: нужен компонент WebView2, которого там нет. Для старых систем остаётся версия 1.9.13."
    Quit
  ${EndIf}
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP|MB_OK "Нужна 64-разрядная Windows.$\r$\n$\r$\n32-битные системы больше не поддерживаются — используйте версию 1.9.13."
    Quit
  ${EndIf}
  SetRegView 64
  !insertmacro CheckWebView2
FunctionEnd

Section "JB VPN" SecMain
  ; Закрываем запущенные клиент и ядро, иначе файлы заняты.
  nsExec::Exec 'taskkill /f /im ${APPEXE}'
  Pop $0
  nsExec::Exec 'taskkill /f /im sing-box.exe'
  Pop $0
  nsExec::Exec 'taskkill /f /im JBVPN-UI.exe'
  Pop $0
  Sleep 800

  ; WebView2 Runtime — без него окно не откроется.
  ${If} $WV2 != "1"
    DetailPrint "Устанавливаем компонент WebView2 Runtime…"
    nsExec::ExecToLog 'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "Invoke-WebRequest -UseBasicParsing -Uri ''https://go.microsoft.com/fwlink/p/?LinkId=2124703'' -OutFile $$env:TEMP\MicrosoftEdgeWebView2Setup.exe"'
    Pop $0

    IfFileExists "$TEMP\MicrosoftEdgeWebView2Setup.exe" 0 wvFail
      ExecWait '"$TEMP\MicrosoftEdgeWebView2Setup.exe" /silent /install' $1
      Sleep 1500
      Delete "$TEMP\MicrosoftEdgeWebView2Setup.exe"
      !insertmacro CheckWebView2
      ${If} $WV2 != "1"
        Goto wvFail
      ${EndIf}
    Goto wvDone

    wvFail:
      MessageBox MB_ICONEXCLAMATION|MB_OK "Не удалось установить компонент WebView2 автоматически.$\r$\n$\r$\nУстановите его вручную («Evergreen Runtime» с сайта Microsoft) и запустите установщик JB VPN снова.$\r$\n$\r$\nСсылка: https://developer.microsoft.com/microsoft-edge/webview2/"
      Abort
    wvDone:
  ${EndIf}

  SetOutPath "$INSTDIR"
  ${If} ${FileExists} "$INSTDIR\${APPEXE}"
    ClearErrors
    FileOpen $9 "$INSTDIR\${APPEXE}" a
    ${If} ${Errors}
      MessageBox MB_ICONSTOP|MB_OK "Файлы JB VPN заняты другим процессом.$\r$\n$\r$\nЗакройте JB VPN (и значок в трее), при необходимости перезагрузите компьютер и запустите установщик снова.$\r$\n$\r$\nЕсли стоит антивирус, добавьте папку установки в исключения."
      Abort
    ${EndIf}
    FileClose $9
  ${EndIf}

  ; Хвосты 1.9.x — больше не нужны. xray.exe и wintun.dll, наоборот, нужны:
  ; xray — транспорт VLESS/Reality, wintun — драйвер TUN-адаптера.
  Delete "$INSTDIR\xray7.exe"
  Delete "$INSTDIR\JBVPN-Check.exe"
  Delete "$INSTDIR\check.txt"
  Delete "$INSTDIR\${APPEXE}"
  Delete "$INSTDIR\sing-box.exe"

  File "/oname=${APPEXE}"      "${PAYLOAD}\JBVPN.exe"
  File "/oname=sing-box.exe"   "${PAYLOAD}\sing-box.exe"
  File "/oname=xray.exe"       "${PAYLOAD}\xray.exe"
  File "/oname=wintun.dll"     "${PAYLOAD}\wintun.dll"
  File "/oname=geoip.dat"      "${PAYLOAD}\geoip.dat"
  File "/oname=geosite.dat"    "${PAYLOAD}\geosite.dat"
  File "/oname=app.ico"        "../src/app.ico"
  File "/oname=README.txt"     "../src/README-1.10.txt"
  File "/oname=LICENSE-sing-box.txt" "${PAYLOAD}\LICENSE-sing-box.txt"
  File "/oname=LICENSE-wintun.txt"   "${PAYLOAD}\LICENSE-wintun.txt"

  nsExec::ExecToLog 'powershell -NoProfile -NonInteractive -Command "Get-ChildItem -LiteralPath $\"$INSTDIR$\" -File -ErrorAction SilentlyContinue | Unblock-File"'
  Pop $0

  WriteUninstaller "$INSTDIR\uninstall.exe"

  CreateDirectory "$SMPROGRAMS\${APPNAME}"
  CreateShortCut "$SMPROGRAMS\${APPNAME}\${APPNAME}.lnk" "$INSTDIR\${APPEXE}" "" "$INSTDIR\app.ico" 0
  CreateShortCut "$SMPROGRAMS\${APPNAME}\Удалить ${APPNAME}.lnk" "$INSTDIR\uninstall.exe"
  CreateShortCut "$DESKTOP\${APPNAME}.lnk" "$INSTDIR\${APPEXE}" "" "$INSTDIR\app.ico" 0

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
  WriteRegStr HKLM "${UNKEY}" "Arch" "64"

  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKLM "${UNKEY}" "EstimatedSize" "$0"
SectionEnd

Section "Uninstall"
  nsExec::Exec 'taskkill /f /im ${APPEXE}'
  Pop $0
  nsExec::Exec 'taskkill /f /im sing-box.exe'
  Pop $0
  Sleep 500

  Delete "$INSTDIR\${APPEXE}"
  Delete "$INSTDIR\sing-box.exe"
  Delete "$INSTDIR\geoip.dat"
  Delete "$INSTDIR\geosite.dat"
  Delete "$INSTDIR\app.ico"
  Delete "$INSTDIR\README.txt"
  Delete "$INSTDIR\LICENSE-sing-box.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"

  Delete "$SMPROGRAMS\${APPNAME}\${APPNAME}.lnk"
  Delete "$SMPROGRAMS\${APPNAME}\Удалить ${APPNAME}.lnk"
  RMDir "$SMPROGRAMS\${APPNAME}"
  Delete "$DESKTOP\${APPNAME}.lnk"

  DeleteRegKey HKLM "${UNKEY}"
SectionEnd

Function un.onInit
  SetRegView 64
FunctionEnd
