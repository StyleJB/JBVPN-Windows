$ErrorActionPreference = "SilentlyContinue"
Unregister-ScheduledTask -TaskName "JBVPN" -Confirm:$false
Unregister-ScheduledTask -TaskName "JBVPN Autostart" -Confirm:$false
