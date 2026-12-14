param(
    [Parameter(Mandatory = $true)][string]$ExePath
)

$ErrorActionPreference = "Stop"
$userId = "$env:USERDOMAIN\$env:USERNAME"
$principal = New-ScheduledTaskPrincipal -UserId $userId -LogonType Interactive -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero)

# Ручной запуск из ярлыка: без автоподключения.
$action = New-ScheduledTaskAction -Execute $ExePath
Register-ScheduledTask -TaskName "JBVPN" -Action $action -Principal $principal -Settings $settings -Force | Out-Null

# Автозапуск при входе: сразу поднимает туннель, уже с правами администратора.
$actionAuto = New-ScheduledTaskAction -Execute $ExePath -Argument "--connect"
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $userId
Register-ScheduledTask -TaskName "JBVPN Autostart" -Action $actionAuto -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
