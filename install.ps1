# Installs the panel as a startup task running as SYSTEM. Run from an elevated PowerShell:
#   .\install.ps1                       # defaults
#   .\install.ps1 -Port 9090 -FirewallProfile Private,Domain
param(
    [string]$InstallDir = 'C:\PalPanel',
    [string]$PalDir     = 'C:\Program Files (x86)\Steam\steamapps\common\PalServer',
    [string]$TaskName   = 'PalworldServer',
    [int]$Port          = 8080,
    [int]$ApiPort       = 8212,
    # Private covers Tailscale on Windows; add Public only if you understand the exposure
    [string[]]$FirewallProfile = @('Private')
)
$ErrorActionPreference = 'Stop'

if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')) {
    throw 'Run this from an elevated (Run as administrator) PowerShell.'
}
if (-not (Test-Path "$PalDir\PalServer.exe")) { throw "PalServer.exe not found in $PalDir" }

New-Item -ItemType Directory -Force $InstallDir | Out-Null
Copy-Item "$PSScriptRoot\server.ps1", "$PSScriptRoot\index.html" $InstallDir -Force
# Only SYSTEM and Administrators can read the panel folder (it holds the allow list and logs)
icacls $InstallDir /inheritance:r /grant 'SYSTEM:(OI)(CI)F' /grant 'Administrators:(OI)(CI)F' | Out-Null

$arg = "-NoProfile -ExecutionPolicy Bypass -File `"$InstallDir\server.ps1`" -PalDir `"$PalDir`" -TaskName $TaskName -Port $Port -ApiPort $ApiPort"
$action   = New-ScheduledTaskAction -Execute powershell.exe -Argument $arg
$trigger  = New-ScheduledTaskTrigger -AtStartup
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName PalworldPanel -Action $action -Trigger $trigger -Settings $settings -User SYSTEM -RunLevel Highest -Force | Out-Null

Get-NetFirewallRule -Name PalworldPanel -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -Name PalworldPanel -DisplayName 'Palworld web panel' -Direction Inbound -Protocol TCP -LocalPort $Port -Action Allow -Profile $FirewallProfile | Out-Null
# Keep Palworld's REST API local-only; the panel talks to it on 127.0.0.1
if (-not (Get-NetFirewallRule -Name Palworld-RESTAPI-Block -ErrorAction SilentlyContinue)) {
    New-NetFirewallRule -Name Palworld-RESTAPI-Block -DisplayName 'Block Palworld REST API from network' -Direction Inbound -Protocol TCP -LocalPort $ApiPort -Action Block -Profile Any | Out-Null
}

Stop-ScheduledTask PalworldPanel -ErrorAction SilentlyContinue
Start-ScheduledTask PalworldPanel
Write-Host "Panel installed. Open http://<this-machine>:$Port and log in as 'admin' with AdminPassword."
