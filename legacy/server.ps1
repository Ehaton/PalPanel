# Palworld web panel. Runs as SYSTEM from the "PalworldPanel" scheduled task (see install.ps1).
# Login: user "admin", password = AdminPassword from PalWorldSettings.ini.
param(
    [string]$PalDir   = 'C:\Program Files (x86)\Steam\steamapps\common\PalServer',
    [string]$TaskName = 'PalworldServer',
    [int]$Port        = 8080,
    [int]$ApiPort     = 8212,
    [int]$GamePort    = 8211,
    # How long a fresh server may take to open its game port before it counts as stuck
    [int]$BootTimeout = 180,
    [string]$BackupDir = 'C:\PalBackups',
    [string]$SteamCmd  = 'C:\steamcmd\steamcmd.exe',
    # Set by the panel itself to run a maintenance job in a separate process
    [string]$Job = ''
)
$ErrorActionPreference = 'Stop'
$Root     = $PSScriptRoot
$IniPath  = "$PalDir\Pal\Saved\Config\WindowsServer\PalWorldSettings.ini"
$ModIni   = "$PalDir\Mods\PalModSettings.ini"
$Workshop = "$PalDir\Mods\Workshop"
$ApiBase  = "http://127.0.0.1:$ApiPort/v1/api"
$AllowFile = "$Root\allowlist.json"
$KickMessage = 'This server is invite-only. Ask the host to approve you, then rejoin.'
$ScheduleFile = "$Root\schedule.json"
$StateFile    = "$Root\schedule-state.json"
$NasCredFile  = "$Root\nas.cred"
$LockFile     = "$Root\job.lock"
$ManualFile   = "$Root\manual-mods.json"
$RolesFile    = "$Root\roles.json"
$PlayersFile  = "$Root\players.json"
$EventsFile   = "$Root\player-events.log"
$ModStore     = "$Root\mod-store"
$Win64        = "$PalDir\Pal\Binaries\Win64"
$Paks         = "$PalDir\Pal\Content\Paks"
$AppId        = 2394010

function Write-Log($msg) { Add-Content "$Root\panel.log" ("{0:u} {1}" -f (Get-Date), $msg) }

# ---------- PalWorldSettings.ini ----------
function Read-OptionBody {
    $line = Get-Content $IniPath | Where-Object { $_ -like 'OptionSettings=(*' } | Select-Object -First 1
    if (-not $line) { throw 'OptionSettings line not found in PalWorldSettings.ini' }
    $body = $line.Substring('OptionSettings=('.Length)
    $body.Substring(0, $body.LastIndexOf(')'))
}

function Split-Options($body) {
    # Split on commas that are outside quotes and parentheses
    $items = New-Object System.Collections.Generic.List[string]
    $sb = New-Object System.Text.StringBuilder
    $depth = 0; $inQ = $false
    foreach ($ch in $body.ToCharArray()) {
        if ($ch -eq '"') { $inQ = -not $inQ }
        elseif (-not $inQ -and $ch -eq '(') { $depth++ }
        elseif (-not $inQ -and $ch -eq ')') { $depth-- }
        if ($ch -eq ',' -and -not $inQ -and $depth -eq 0) { $items.Add($sb.ToString()); [void]$sb.Clear(); continue }
        [void]$sb.Append($ch)
    }
    if ($sb.Length) { $items.Add($sb.ToString()) }
    $items
}

function Get-Settings {
    foreach ($it in (Split-Options (Read-OptionBody))) {
        $i = $it.IndexOf('=')
        $k = $it.Substring(0, $i); $v = $it.Substring($i + 1)
        if ($v -match '^".*"$')              { $t = 'string'; $val = $v.Substring(1, $v.Length - 2) }
        elseif ($v -in 'True', 'False')      { $t = 'bool';   $val = ($v -eq 'True') }
        elseif ($v -match '^-?\d+(\.\d+)?$') { $t = 'number'; $val = $v }
        else                                 { $t = 'raw';    $val = $v }
        [pscustomobject]@{ key = $k; type = $t; value = $val }
    }
}

function Get-AdminPassword { (Get-Settings | Where-Object key -eq 'AdminPassword').value }

function Save-Settings($items) {
    $parts = foreach ($s in $items) {
        if ($s.key -notmatch '^[A-Za-z0-9_]+$') { throw "Invalid setting name: $($s.key)" }
        $v = [string]$s.value
        if ($v -match '[\r\n]') { throw "$($s.key) cannot contain line breaks" }
        switch ($s.type) {
            'string' { '{0}="{1}"' -f $s.key, ($v -replace '"', '') }
            'bool'   { '{0}={1}' -f $s.key, $(if ($v -eq 'True') { 'True' } else { 'False' }) }
            'number' { if ($v -notmatch '^-?\d+(\.\d+)?$') { throw "$($s.key) must be a number" }; '{0}={1}' -f $s.key, $v }
            default  { '{0}={1}' -f $s.key, $v }
        }
    }
    Copy-Item $IniPath "$IniPath.bak" -Force
    $new = foreach ($l in (Get-Content $IniPath)) {
        if ($l -like 'OptionSettings=(*') { 'OptionSettings=(' + ($parts -join ',') + ')' } else { $l }
    }
    Set-Content $IniPath $new -Encoding UTF8
}

# ---------- Server process + REST API ----------
function Get-ServerProc { Get-Process -Name 'PalServer-Win64-Shipping-Cmd' -ErrorAction SilentlyContinue | Select-Object -First 1 }

function Invoke-PalApi($method, $path, $body) {
    $auth = 'Basic ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes("admin:$(Get-AdminPassword)"))
    $p = @{ Uri = "$ApiBase/$path"; Method = $method; Headers = @{ Authorization = $auth }; TimeoutSec = 10; UseBasicParsing = $true }
    if ($null -ne $body) { $p.Body = ($body | ConvertTo-Json -Compress); $p.ContentType = 'application/json' }
    Invoke-RestMethod @p
}

function Stop-PalServer {
    if (Get-ServerProc) {
        try {
            Invoke-PalApi POST 'save' $null | Out-Null
            Invoke-PalApi POST 'shutdown' @{ waittime = 5; message = 'Server restarting in 5 seconds' } | Out-Null
        } catch { Write-Log "graceful shutdown failed: $($_.Exception.Message)" }
        $deadline = (Get-Date).AddSeconds(60)
        while ((Get-ServerProc) -and (Get-Date) -lt $deadline) { Start-Sleep 2 }
    }
    Stop-ScheduledTask $TaskName -ErrorAction SilentlyContinue
    Get-Process PalServer, PalServer-Win64-Shipping-Cmd -ErrorAction SilentlyContinue | Stop-Process -Force
}

function Start-PalServer {
    if (Get-ServerProc) { return }
    # Manual mod files can only be swapped while the server isn't holding them open
    try { Invoke-ManualApply } catch { Write-Log "manual mod apply failed: $($_.Exception.Message)" }
    try { Install-RolesMod | Out-Null } catch { Write-Log "roles script install failed: $($_.Exception.Message)" }
    Start-ScheduledTask $TaskName
}

function Test-GameReady { [bool](Get-NetUDPEndpoint -LocalPort $GamePort -ErrorAction SilentlyContinue) }

function Get-Status {
    $p = Get-ServerProc
    $s = [ordered]@{ running = [bool]$p }
    if ($p) {
        $s.memMB = [int]($p.WorkingSet64 / 1MB)
        $u = (Get-Date) - $p.StartTime
        $s.uptime = '{0}d {1}h {2}m' -f $u.Days, $u.Hours, $u.Minutes
        $s.ready = Test-GameReady
        $s.startedSec = [int]$u.TotalSeconds
        $s.bootTimeout = $BootTimeout
        if ($s.ready) {
            try { $s.info = Invoke-PalApi GET 'info' $null; $s.metrics = Invoke-PalApi GET 'metrics' $null }
            catch { $s.apiError = $_.Exception.Message }
        }
    }
    $boot = (Get-State)['result_boot']
    if ($boot -and ((Get-Date) - [datetime]$boot.at).TotalHours -lt 24) { $s.bootNote = $boot }
    $s
}

function Invoke-BootWatch {
    # Records which mods were on at the last good boot, and rolls back newly enabled
    # mods if a fresh server never opens its game port (a mod hung it while loading)
    $p = Get-ServerProc
    if (-not $p -or (Get-RunningJob)) { return }
    $state = Get-State
    if (Test-GameReady) {
        if ($state['bootOkPid'] -ne $p.Id) {
            Set-State 'bootOkPid' $p.Id
            Set-State 'lastGoodMods' @(@(Get-ManualMods) | Where-Object enabled | ForEach-Object { $_.id })
        }
        return
    }
    if (((Get-Date) - $p.StartTime).TotalSeconds -lt $BootTimeout -or $state['bootHungPid'] -eq $p.Id) { return }
    Set-State 'bootHungPid' $p.Id
    $at = (Get-Date).ToString('yyyy-MM-dd HH:mm')
    if (-not $state.ContainsKey('lastGoodMods')) {
        Write-Log 'server stuck starting; no known-good mod list yet, so nothing was rolled back'
        Set-State 'result_boot' @{ at = $at; ok = $false; message = "The server didn't finish starting within $BootTimeout seconds. Check ue4ss\UE4SS.log and recently enabled mods." }
        return
    }
    $good = @($state['lastGoodMods'])
    $mods = @(Get-ManualMods)
    $suspects = @($mods | Where-Object { $_.enabled -and $_.id -notin $good })
    if (-not $suspects.Count) {
        Write-Log 'server stuck starting with only known-good mods enabled'
        Set-State 'result_boot' @{ at = $at; ok = $false; message = "The server didn't finish starting within $BootTimeout seconds, and no mods changed since the last good start." }
        return
    }
    foreach ($m in $suspects) {
        $m.enabled = $false
        $m | Add-Member -NotePropertyName note -NotePropertyValue "Turned off automatically on $at because the server hung while starting with it" -Force
    }
    Save-ManualMods $mods
    $names = ($suspects | ForEach-Object { $_.name }) -join ', '
    Write-Log "server hung starting; rolled back: $names"
    Set-State 'result_boot' @{ at = $at; ok = $false; message = "The server hung while starting, so these newly enabled mods were turned off and the server restarted: $names" }
    Stop-ScheduledTask $TaskName -ErrorAction SilentlyContinue
    Get-Process PalServer, PalServer-Win64-Shipping-Cmd -ErrorAction SilentlyContinue | Stop-Process -Force
    Start-Sleep 3
    Start-PalServer
}

# ---------- Allow list ----------
# Palworld has no whitelist, so the panel polls the player list and kicks anyone not approved.
$script:Blocked = @{}

function Get-Allow {
    if (Test-Path $AllowFile) {
        $a = Get-Content $AllowFile -Raw | ConvertFrom-Json
        [pscustomobject]@{ enforce = [bool]$a.enforce; players = @($a.players | Where-Object { $_.userId }) }
    } else { [pscustomobject]@{ enforce = $false; players = @() } }
}

function Save-Allow($enforce, $players) {
    ConvertTo-Json -InputObject ([pscustomobject]@{ enforce = [bool]$enforce; players = @($players) }) -Depth 4 | Set-Content $AllowFile -Encoding UTF8
}

function Add-Allow($userId, $name) {
    if (-not $userId) { throw 'User ID is required' }
    $a = Get-Allow
    $players = @($a.players | Where-Object { $_.userId -ne $userId })
    $players += [pscustomobject]@{ userId = $userId; name = $name; added = (Get-Date).ToString('yyyy-MM-dd') }
    Save-Allow $a.enforce $players
    $script:Blocked.Remove($userId)
    Write-Log "allowlist approved $name $userId"
}

function Invoke-AllowCheck {
    $a = Get-Allow
    if (-not $a.enforce -or -not (Get-ServerProc) -or -not (Test-GameReady)) { return }
    $ids = @($a.players | ForEach-Object { $_.userId })
    foreach ($p in @((Invoke-PalApi GET 'players' $null).players)) {
        # Players still loading in can show up without an ID; catch them on the next pass
        if (-not $p.userId -or $ids -contains $p.userId) { continue }
        Invoke-PalApi POST 'kick' @{ userid = $p.userId; message = $KickMessage } | Out-Null
        $script:Blocked[$p.userId] = [pscustomobject]@{ userId = $p.userId; name = $p.name; at = (Get-Date).ToString('yyyy-MM-dd HH:mm') }
        Write-Log "allowlist kicked $($p.name) $($p.userId)"
    }
}

# ---------- Maintenance: schedule, backups, updates ----------
function Get-Schedule {
    $d = [ordered]@{
        restart = [ordered]@{ enabled = $true;  time = '05:00'; warnMinutes = 10; backupFirst = $true; updateIfAvailable = $true }
        backup  = [ordered]@{ enabled = $true;  time = '04:00'; keepDays = 7; nasPath = ''; nasUser = '' }
        update  = [ordered]@{ enabled = $true;  time = '04:30'; autoApply = $false }
    }
    if (Test-Path $ScheduleFile) {
        $f = Get-Content $ScheduleFile -Raw | ConvertFrom-Json
        foreach ($s in @($d.Keys)) {
            if (-not $f.$s) { continue }
            foreach ($k in @($d[$s].Keys)) { if ($null -ne $f.$s.$k) { $d[$s][$k] = $f.$s.$k } }
        }
    }
    $d
}

function Save-Schedule($in) {
    $d = Get-Schedule
    foreach ($s in @($d.Keys)) {
        if (-not $in.$s) { continue }
        foreach ($k in @($d[$s].Keys)) {
            $v = $in.$s.$k
            if ($null -eq $v) { continue }
            switch -Regex ($k) {
                '^time$'                   { if ($v -notmatch '^([01]\d|2[0-3]):[0-5]\d$') { throw "$s time must be HH:mm" }; $d[$s][$k] = [string]$v }
                '^(warnMinutes|keepDays)$' { $n = [int]$v; if ($n -lt 0 -or $n -gt 365) { throw "$k is out of range" }; $d[$s][$k] = $n }
                '^nasPath$'                { if ($v -and $v -notmatch '^\\\\[^\\]+\\[^\\]+') { throw 'NAS path must look like \\server\share\folder' }; $d[$s][$k] = [string]$v }
                '^nasUser$'                { $d[$s][$k] = [string]$v }
                default                    { $d[$s][$k] = [bool]$v }
            }
        }
    }
    $d | ConvertTo-Json -Depth 5 | Set-Content $ScheduleFile -Encoding UTF8
}

function Get-State {
    $h = @{}
    if (Test-Path $StateFile) { (Get-Content $StateFile -Raw | ConvertFrom-Json).PSObject.Properties | ForEach-Object { $h[$_.Name] = $_.Value } }
    $h
}
function Set-State($key, $value) { $h = Get-State; $h[$key] = $value; $h | ConvertTo-Json -Depth 5 | Set-Content $StateFile -Encoding UTF8 }

function Get-RunningJob {
    if (-not (Test-Path $LockFile)) { return $null }
    $l = Get-Content $LockFile -Raw | ConvertFrom-Json
    if (Get-Process -Id $l.pid -ErrorAction SilentlyContinue) { return $l }
    Remove-Item $LockFile -ErrorAction SilentlyContinue
    $null
}

function Start-PanelJob($name) {
    if ($name -notin 'backup', 'check', 'update', 'restart') { throw "Unknown job $name" }
    $running = Get-RunningJob
    if ($running) { throw "Another job is already running ($($running.job))" }
    $argLine = "-NoProfile -ExecutionPolicy Bypass -File `"$PSCommandPath`" -PalDir `"$PalDir`" -TaskName $TaskName -ApiPort $ApiPort -BackupDir `"$BackupDir`" -SteamCmd `"$SteamCmd`" -Job $name"
    Start-Process powershell.exe -ArgumentList $argLine -WindowStyle Hidden | Out-Null
    Write-Log "job $name queued"
}

function Send-Warnings([int]$minutes, $reason) {
    if (-not (Get-ServerProc) -or $minutes -le 0) { return }
    try { $online = @((Invoke-PalApi GET 'players' $null).players).Count } catch { $online = 0 }
    # Nobody to warn, so don't make anyone wait
    if ($online -eq 0) { return }
    $marks = @(@($minutes, 5, 1) | Where-Object { $_ -le $minutes } | Sort-Object -Unique -Descending)
    for ($i = 0; $i -lt $marks.Count; $i++) {
        $m = $marks[$i]
        try { Invoke-PalApi POST 'announce' @{ message = "Server $reason in $m minute$(if ($m -ne 1) { 's' })." } | Out-Null } catch {}
        $next = if ($i + 1 -lt $marks.Count) { $marks[$i + 1] } else { 0 }
        Start-Sleep -Seconds (($m - $next) * 60)
    }
}

function Connect-Nas {
    $cfg = Get-Schedule
    $path = $cfg.backup.nasPath
    if (-not $path) { throw 'No NAS path set' }
    if (-not (Test-Path $NasCredFile)) { throw 'NAS password not saved' }
    $cred = New-Object System.Management.Automation.PSCredential($cfg.backup.nasUser, (Get-Content $NasCredFile | ConvertTo-SecureString))
    $share = ($path -split '\\' | Select-Object -First 4) -join '\'
    Get-PSDrive PalNas -ErrorAction SilentlyContinue | Remove-PSDrive
    New-PSDrive -Name PalNas -PSProvider FileSystem -Root $share -Credential $cred -Scope Script | Out-Null
    New-Item -ItemType Directory -Force $path | Out-Null
    $path
}

function Remove-OldBackups($dir, [int]$days) {
    if ($days -le 0) { return }
    Get-ChildItem $dir -Filter 'palworld-*.zip' | Where-Object LastWriteTime -lt (Get-Date).AddDays(-$days) | Remove-Item -Force
}

function Invoke-Backup {
    $cfg = Get-Schedule
    if (Get-ServerProc) { try { Invoke-PalApi POST 'save' $null | Out-Null; Start-Sleep 5 } catch { Write-Log "save before backup failed: $($_.Exception.Message)" } }
    $stamp = Get-Date -Format 'yyyy-MM-dd_HHmmss'
    # Copy first so the zip never reads files the server is writing
    $tmp = Join-Path $env:TEMP "palbak_$stamp"
    Copy-Item "$PalDir\Pal\Saved\SaveGames" "$tmp\SaveGames" -Recurse
    # Skip Palworld's own rolling snapshots; these zips replace them
    Get-ChildItem "$tmp\SaveGames" -Directory -Recurse -Filter backup | Remove-Item -Recurse -Force
    New-Item -ItemType Directory "$tmp\Config" | Out-Null
    Copy-Item "$PalDir\Pal\Saved\Config\WindowsServer\PalWorldSettings.ini", "$PalDir\Pal\Saved\Config\WindowsServer\Engine.ini", $ModIni "$tmp\Config" -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force $BackupDir | Out-Null
    $zip = Join-Path $BackupDir "palworld-$stamp.zip"
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    try { [IO.Compression.ZipFile]::CreateFromDirectory($tmp, $zip, 'Optimal', $false) } finally { Remove-Item $tmp -Recurse -Force }
    Remove-OldBackups $BackupDir $cfg.backup.keepDays
    $msg = "Backup saved ({0:N1} MB)" -f ((Get-Item $zip).Length / 1MB)
    if ($cfg.backup.nasPath) {
        $dest = Connect-Nas
        Copy-Item $zip $dest -Force
        Remove-OldBackups $dest $cfg.backup.keepDays
        $msg += ' and copied to the NAS'
    }
    $msg
}

function Install-SteamCmd {
    if (Test-Path $SteamCmd) { return }
    $dir = Split-Path $SteamCmd
    New-Item -ItemType Directory -Force $dir | Out-Null
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    Invoke-WebRequest 'https://steamcdn-a.akamaihd.net/client/installer/steamcmd.zip' -OutFile "$dir\steamcmd.zip" -UseBasicParsing
    Expand-Archive "$dir\steamcmd.zip" $dir -Force
    Remove-Item "$dir\steamcmd.zip"
    $sig = Get-AuthenticodeSignature $SteamCmd
    if ($sig.Status -ne 'Valid' -or $sig.SignerCertificate.Subject -notmatch 'Valve') { Remove-Item $SteamCmd -Force; throw 'steamcmd.exe failed its signature check' }
    Write-Log 'steamcmd installed'
}

function Get-InstalledBuild {
    # Steam client and SteamCMD each keep a manifest; the newer one wins
    $manifests = "$PalDir\steamapps\appmanifest_$AppId.acf", "$(Split-Path (Split-Path $PalDir))\appmanifest_$AppId.acf"
    $ids = foreach ($m in $manifests) { if (Test-Path $m) { [regex]::Match((Get-Content $m -Raw), '"buildid"\s+"(\d+)"').Groups[1].Value } }
    [int64](@($ids | Where-Object { $_ } | ForEach-Object { [int64]$_ }) | Measure-Object -Maximum).Maximum
}

function Get-LatestBuild {
    Install-SteamCmd
    # SteamCMD updates itself on the first run and may print nothing useful, so try twice
    for ($i = 0; $i -lt 2; $i++) {
        $out = & $SteamCmd +login anonymous +app_info_update 1 +app_info_print $AppId +quit 2>&1 | Out-String
        $m = [regex]::Match($out, '"branches"\s*\{\s*"public"\s*\{\s*"buildid"\s*"(\d+)"')
        if ($m.Success) { return [int64]$m.Groups[1].Value }
    }
    throw 'Could not read the latest build from SteamCMD'
}

function Invoke-UpdateCheck {
    $installed = Get-InstalledBuild
    $latest = Get-LatestBuild
    Set-State 'update' @{ installed = $installed; latest = $latest; available = ($latest -gt $installed); checkedAt = (Get-Date).ToString('yyyy-MM-dd HH:mm') }
    if ($latest -gt $installed) { "Update available: build $installed -> $latest" } else { "Up to date (build $installed)" }
}

function Update-PalFiles {
    # Assumes the server is stopped
    $out = & $SteamCmd +force_install_dir $PalDir +login anonymous +app_update $AppId validate +quit 2>&1 | Out-String
    if ($out -notmatch "Success! App '$AppId' fully installed") {
        $tail = ($out.Trim() -split "`n" | Select-Object -Last 3) -join ' '
        throw "SteamCMD update failed: $tail"
    }
    Invoke-UpdateCheck | Out-Null
    "Updated to build $(Get-InstalledBuild)"
}

function Invoke-Update {
    $check = Invoke-UpdateCheck
    if (-not (Get-State).update.available) { return $check }
    Send-Warnings (Get-Schedule).restart.warnMinutes 'updating'
    Stop-PalServer
    try { Update-PalFiles } finally { Start-PalServer }
}

function Invoke-DailyRestart {
    $cfg = Get-Schedule
    $parts = @()
    Send-Warnings $cfg.restart.warnMinutes 'restarting for maintenance'
    if ($cfg.restart.backupFirst) { try { $parts += Invoke-Backup } catch { $parts += "backup failed: $($_.Exception.Message)" } }
    Stop-PalServer
    try {
        if ($cfg.restart.updateIfAvailable) {
            try {
                $parts += Invoke-UpdateCheck
                if ((Get-State).update.available) { $parts += Update-PalFiles }
            } catch { $parts += "update skipped: $($_.Exception.Message)" }
        }
    } finally { Start-PalServer }
    (@('Restarted') + $parts) -join '; '
}

function Invoke-PanelJob($name) {
    Set-Content $LockFile (@{ job = $name; pid = $PID; started = (Get-Date).ToString('yyyy-MM-dd HH:mm') } | ConvertTo-Json)
    Write-Log "job $name started"
    try {
        $msg = switch ($name) {
            'backup'  { Invoke-Backup }
            'check'   { Invoke-UpdateCheck }
            'update'  { Invoke-Update }
            'restart' { Invoke-DailyRestart }
        }
        Set-State "result_$name" @{ at = (Get-Date).ToString('yyyy-MM-dd HH:mm'); ok = $true; message = [string]$msg }
        Write-Log "job $name ok: $msg"
    } catch {
        Set-State "result_$name" @{ at = (Get-Date).ToString('yyyy-MM-dd HH:mm'); ok = $false; message = $_.Exception.Message }
        Write-Log "job $name failed: $($_.Exception.Message)"
        # Never leave the server down after a failed restart or update
        if ($name -in 'restart', 'update') { try { Start-PalServer } catch {} }
    } finally { Remove-Item $LockFile -ErrorAction SilentlyContinue }
}

function Invoke-Scheduler {
    $cfg = Get-Schedule
    $state = Get-State
    $now = Get-Date
    $today = $now.ToString('yyyy-MM-dd')
    foreach ($name in 'backup', 'update', 'restart') {
        $c = $cfg[$name]
        if (-not $c.enabled -or $state["lastRun_$name"] -eq $today) { continue }
        $due = [datetime]::ParseExact($c.time, 'HH:mm', $null)
        # A 30-minute window lets a job start late if another one is still running
        if ($now -lt $due -or $now -ge $due.AddMinutes(30) -or (Get-RunningJob)) { continue }
        Set-State "lastRun_$name" $today
        Start-PanelJob $(if ($name -eq 'update') { if ($c.autoApply) { 'update' } else { 'check' } } else { $name })
    }
}

function Get-Backups {
    if (-not (Test-Path $BackupDir)) { return }
    Get-ChildItem $BackupDir -Filter 'palworld-*.zip' | Sort-Object LastWriteTime -Descending | Select-Object -First 20 |
        ForEach-Object { [pscustomobject]@{ name = $_.Name; sizeMB = [math]::Round($_.Length / 1MB, 1); at = $_.LastWriteTime.ToString('yyyy-MM-dd HH:mm') } }
}

# ---------- Player roles ----------
# Palworld has no admin list; admin is the PalPlayerController.bAdmin flag that /AdminPassword sets.
# A small UE4SS script (PalPanelRoles) sets that flag for players marked Admin here.
$RolesLua = @'
-- Managed by the Palworld panel. Grants in-game admin (the flag /AdminPassword sets)
-- to every player whose ID is listed in admins.txt, and reports live roles in status.txt.
local dir = "__DIR__"
local granted = {}

local function toU32(v)
    v = math.tointeger(v) or 0
    if v < 0 then v = v + 0x100000000 end
    return string.format("%08X", v)
end

local function uidOf(state)
    local g = state.PlayerUId
    return toU32(g.A) .. toU32(g.B) .. toU32(g.C) .. toU32(g.D)
end

local function readAdmins()
    local set = {}
    local f = io.open(dir .. "admins.txt", "r")
    if f then
        for line in f:lines() do
            local id = line:match("^%s*(%x+)%s*$")
            if id then set[id:upper()] = true end
        end
        f:close()
    end
    return set
end

LoopAsync(5000, function()
    local ok, err = pcall(function()
        local admins = readAdmins()
        local online = {}
        for _, pc in ipairs(FindAllOf("PalPlayerController") or {}) do
            if pc:IsValid() then
                local state = pc.PlayerState
                if state and state:IsValid() then
                    local uid = uidOf(state)
                    if admins[uid] and not pc.bAdmin then
                        pc.bAdmin = true
                        granted[uid] = true
                        print("[PalPanelRoles] granted admin to " .. uid .. "\n")
                    elseif granted[uid] and not admins[uid] and pc.bAdmin then
                        -- Only undo admin we granted, so /AdminPassword logins keep working
                        pc.bAdmin = false
                        granted[uid] = nil
                        print("[PalPanelRoles] revoked admin from " .. uid .. "\n")
                    end
                    table.insert(online, uid .. "=" .. (pc.bAdmin and "admin" or "player"))
                end
            end
        end
        local f = io.open(dir .. "status.txt", "w")
        if f then
            f:write(os.time() .. "\n" .. table.concat(online, "\n"))
            f:close()
        end
    end)
    if not ok then print("[PalPanelRoles] " .. tostring(err) .. "\n") end
    return false
end)

print("[PalPanelRoles] loaded\n")
'@

function Get-RolesDir { "$(Get-Ue4ssModsDir)\PalPanelRoles" }

function Get-Roles {
    if (Test-Path $RolesFile) { $r = ConvertFrom-Json (Get-Content $RolesFile -Raw); @($r.admins | Where-Object { $_.playerId }) } else { @() }
}

function ConvertTo-PlayerKey($id) { ([string]$id -replace '[^0-9A-Fa-f]', '').ToUpper() }

function Install-RolesMod {
    # Returns $true when the script was newly written, which needs one restart to load
    if (-not (Test-Ue4ss)) { return $false }
    $dir = Get-RolesDir
    New-Item -ItemType Directory -Force "$dir\Scripts" | Out-Null
    $lua = $RolesLua.Replace('__DIR__', ($dir.Replace('\', '/') + '/'))
    $main = "$dir\Scripts\main.lua"
    $fresh = -not (Test-Path $main) -or (Get-Content $main -Raw) -ne $lua
    $noBom = New-Object System.Text.UTF8Encoding($false)
    if ($fresh) { [IO.File]::WriteAllText($main, $lua, $noBom) }
    if (-not (Test-Path "$dir\enabled.txt")) { [IO.File]::WriteAllText("$dir\enabled.txt", '', $noBom) }
    [IO.File]::WriteAllLines("$dir\admins.txt", [string[]]@(Get-Roles | ForEach-Object { ConvertTo-PlayerKey $_.playerId }), $noBom)
    $fresh
}

function Get-RolesLive {
    # The script rewrites status.txt every 5 seconds; a stale file means it isn't loaded
    $file = "$(Get-RolesDir)\status.txt"
    $live = @{}
    if (-not (Test-Path $file)) { return @{ active = $false; live = $live } }
    $lines = @(Get-Content $file)
    try { $age = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds() - [int64]$lines[0] } catch { $age = [int64]::MaxValue }
    foreach ($l in ($lines | Select-Object -Skip 1)) { if ($l -match '^(\w+)=(\w+)$') { $live[$Matches[1]] = $Matches[2] } }
    @{ active = ($age -lt 30 -and [bool](Get-ServerProc)); live = $live }
}

function Set-PlayerRole($playerId, $userId, $name, $role) {
    $key = ConvertTo-PlayerKey $playerId
    if ($key.Length -ne 32) { throw 'A player ID (32 hex characters) is required' }
    if ($role -notin 'admin', 'player') { throw "Unknown role '$role'" }
    $admins = @(Get-Roles | Where-Object { (ConvertTo-PlayerKey $_.playerId) -ne $key })
    if ($role -eq 'admin') { $admins += [pscustomobject]@{ playerId = $key; userId = $userId; name = $name; added = (Get-Date).ToString('yyyy-MM-dd') } }
    ConvertTo-Json -InputObject ([pscustomobject]@{ admins = @($admins) }) -Depth 4 | Set-Content $RolesFile -Encoding UTF8
    Write-Log "role $role for $name $key"
    Install-RolesMod
}

# ---------- Player history ----------
# Every player the server sees gets a record (first/last seen, playtime, sessions, level, notes),
# kept in memory and saved to players.json. Joins and leaves go to player-events.log.
$script:Roster = @{}
$script:OnlineNow = @{}
$script:LastTrack = $null

function New-RosterEntry($key, $userId, $name) {
    [pscustomobject]@{
        playerId = $key; userId = $userId; name = $name; names = @($name | Where-Object { $_ })
        firstSeen = $null; lastSeen = $null; playMinutes = 0.0; sessions = 0
        level = $null; buildings = $null; ping = $null; ip = $null; note = ''; banned = $false
    }
}

function Initialize-Roster {
    if (Test-Path $PlayersFile) {
        # Assign first: Windows PowerShell's ConvertFrom-Json emits a JSON array as one object, so @(...) wouldn't unroll it
        $saved = ConvertFrom-Json (Get-Content $PlayersFile -Raw)
        foreach ($p in $saved) {
            if ($p.playerId -isnot [string]) { continue }
            # Never-tracked records only had a save file's write time as "last seen", which every autosave bumps
            if (-not [int]$p.sessions) { $p | Add-Member -NotePropertyName lastSeen -NotePropertyValue $null -Force }
            $script:Roster[$p.playerId] = $p
        }
    }
    # Seed admins (known player IDs) before approved players (only user IDs) so neither duplicates the other
    foreach ($r in @(Get-Roles)) {
        $key = ConvertTo-PlayerKey $r.playerId
        if (-not $script:Roster.ContainsKey($key)) { $script:Roster[$key] = New-RosterEntry $key $r.userId $r.name }
    }
    foreach ($a in @((Get-Allow).players)) {
        if (-not ($script:Roster.Values | Where-Object userId -eq $a.userId)) { $script:Roster["user:$($a.userId)"] = New-RosterEntry "user:$($a.userId)" $a.userId $a.name }
    }
    # Drop user-ID placeholders once the same player has a real player-ID record
    foreach ($k in @($script:Roster.Keys | Where-Object { $_ -like 'user:*' })) {
        $uid = $script:Roster[$k].userId
        if ($script:Roster.Values | Where-Object { $_.userId -eq $uid -and $_.playerId -notlike 'user:*' }) { $script:Roster.Remove($k) }
    }
    # Backfill first seen from when each player's save was created (write times are useless: autosaves touch every file)
    $world = Get-ChildItem "$PalDir\Pal\Saved\SaveGames\0" -Directory -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($world) {
        foreach ($f in Get-ChildItem "$($world.FullName)\Players" -Filter '*.sav' -ErrorAction SilentlyContinue | Where-Object { $_.BaseName -match '^[0-9A-Fa-f]{32}$' }) {
            $key = $f.BaseName.ToUpper()
            if (-not $script:Roster.ContainsKey($key)) { $script:Roster[$key] = New-RosterEntry $key $null 'Unknown (from save file)' }
            $e = $script:Roster[$key]
            if (-not $e.firstSeen) { $e.firstSeen = $f.CreationTime.ToString('s') }
        }
    }
    Save-Roster
}

function Save-Roster { ConvertTo-Json -InputObject @($script:Roster.Values) -Depth 4 | Set-Content $PlayersFile -Encoding UTF8 }

function Add-PlayerEvent($kind, $e) {
    Add-Content $EventsFile ('{0}|{1}|{2}|{3}' -f (Get-Date).ToString('yyyy-MM-dd HH:mm:ss'), $kind, $e.name, $e.playerId)
}

function Find-RosterEntry($key, $userId) {
    if ($script:Roster.ContainsKey($key)) { return $script:Roster[$key] }
    # A seeded entry is keyed by user ID until the player is first seen in game
    $seed = "user:$userId"
    if ($userId -and $script:Roster.ContainsKey($seed)) {
        $e = $script:Roster[$seed]
        $script:Roster.Remove($seed)
        $e.playerId = $key
        $script:Roster[$key] = $e
        return $e
    }
    $null
}

function Invoke-PlayerTracker {
    $now = Get-Date
    if (-not (Get-ServerProc) -or -not (Test-GameReady)) {
        # Everyone online was disconnected by the server going down
        if ($script:OnlineNow.Count) {
            foreach ($k in @($script:OnlineNow.Keys)) { if ($script:Roster[$k]) { Add-PlayerEvent 'left (server stopped)' $script:Roster[$k] } }
            $script:OnlineNow = @{}
            Save-Roster
        }
        $script:LastTrack = $null
        return
    }
    $list = @((Invoke-PalApi GET 'players' $null).players)
    # Only count playtime across consecutive checks, not across panel or server downtime
    $elapsed = if ($script:LastTrack) { ($now - $script:LastTrack).TotalMinutes } else { 0 }
    if ($elapsed -gt 1) { $elapsed = 0 }
    $script:LastTrack = $now
    $seen = @{}
    foreach ($p in $list) {
        $key = ConvertTo-PlayerKey $p.playerId
        if ($key.Length -ne 32) { continue }
        $seen[$key] = $true
        $e = Find-RosterEntry $key $p.userId
        if (-not $e) { $e = New-RosterEntry $key $p.userId $p.name; $script:Roster[$key] = $e }
        # A save-file record and an allow-list placeholder are the same person; keep one
        $seed = "user:$($p.userId)"
        if ($script:Roster.ContainsKey($seed)) {
            if (-not $e.note) { $e.note = $script:Roster[$seed].note }
            $script:Roster.Remove($seed)
        }
        if (-not $e.firstSeen) { $e.firstSeen = $now.ToString('s') }
        if (-not $script:OnlineNow.ContainsKey($key)) { $e.sessions = [int]$e.sessions + 1; Add-PlayerEvent 'joined' $e }
        else { $e.playMinutes = [double]$e.playMinutes + $elapsed }
        if ($p.name -and $p.name -ne $e.name) { $e.name = $p.name }
        if ($p.name -and @($e.names) -notcontains $p.name) { $e.names = @(@($e.names) + $p.name) }
        $e.userId = $p.userId; $e.lastSeen = $now.ToString('s')
        $e.level = $p.level; $e.buildings = $p.building_count; $e.ping = [int]$p.ping; $e.ip = $p.ip
    }
    foreach ($k in @($script:OnlineNow.Keys)) { if (-not $seen[$k] -and $script:Roster[$k]) { Add-PlayerEvent 'left' $script:Roster[$k] } }
    $changed = $seen.Count -or $script:OnlineNow.Count
    $script:OnlineNow = $seen
    if ($changed) { Save-Roster }
}

function Get-BannedUserIds {
    $file = "$PalDir\Pal\Saved\SaveGames\banlist.txt"
    if (Test-Path $file) { @(Get-Content $file | ForEach-Object { $_.Trim() } | Where-Object { $_ }) } else { @() }
}

function Get-RosterView {
    $allowed = @((Get-Allow).players | ForEach-Object { $_.userId })
    $admins = @(Get-Roles | ForEach-Object { ConvertTo-PlayerKey $_.playerId })
    $banned = Get-BannedUserIds
    foreach ($e in $script:Roster.Values) {
        [pscustomobject]@{
            playerId = $e.playerId; userId = $e.userId; name = $e.name; names = @($e.names)
            online = $script:OnlineNow.ContainsKey($e.playerId)
            firstSeen = $e.firstSeen; lastSeen = $e.lastSeen; playMinutes = [math]::Round([double]$e.playMinutes); sessions = [int]$e.sessions
            level = $e.level; buildings = $e.buildings; ping = $e.ping; ip = $e.ip; note = [string]$e.note
            allowed = ($allowed -contains $e.userId); role = $(if ($admins -contains $e.playerId) { 'admin' } else { 'player' })
            banned = ([bool]$e.banned -or ($banned -contains $e.userId))
        }
    }
}

function Get-PlayerEvents([int]$count = 60) {
    if (-not (Test-Path $EventsFile)) { return }
    $lines = @(Get-Content $EventsFile -Tail $count)
    [array]::Reverse($lines)
    foreach ($l in $lines) {
        $f = $l -split '\|', 4
        if ($f.Count -eq 4) { [pscustomobject]@{ at = $f[0]; kind = $f[1]; name = $f[2]; playerId = $f[3] } }
    }
}

function Set-RosterFlag($userId, $prop, $value) {
    foreach ($e in @($script:Roster.Values | Where-Object userId -eq $userId)) { $e.$prop = $value }
    Save-Roster
}

# ---------- Mods ----------
function Get-ModLines { if (Test-Path $ModIni) { @(Get-Content $ModIni) } else { @('[PalModSettings]') } }
function Get-ActiveMods { @(Get-ModLines | Where-Object { $_ -match '^ActiveModList=' } | ForEach-Object { $_.Substring(14).Trim() }) }
function Get-ModsGlobal { [bool](Get-ModLines | Where-Object { $_ -match '^bGlobalEnableMod=true' }) }

function Set-ModIni([bool]$global, $active) {
    $out = New-Object System.Collections.Generic.List[string]
    foreach ($l in (Get-ModLines)) {
        if ($l -match '^(ActiveModList|bGlobalEnableMod)=') { continue }
        $out.Add($l)
        if ($l -match '^\[PalModSettings\]') {
            $out.Add("bGlobalEnableMod=$(if ($global) { 'True' } else { 'False' })")
            foreach ($m in ($active | Select-Object -Unique)) { $out.Add("ActiveModList=$m") }
        }
    }
    # No BOM, matching the file the server generates
    [IO.File]::WriteAllLines($ModIni, [string[]]$out, (New-Object System.Text.UTF8Encoding($false)))
}

function Get-WorkshopRoot {
    # Honor WorkshopRootDir (e.g. Steam's workshop\content\1623730) like the server does
    $line = Get-ModLines | Where-Object { $_ -match '^WorkshopRootDir=\S' } | Select-Object -First 1
    if ($line) { $line.Substring(16).Trim() } else { $Workshop }
}

function Read-ModInfo($dir) {
    $info = Join-Path $dir 'Info.json'
    $raw = Get-Content $info -Raw
    $j = $raw | ConvertFrom-Json
    $name = @($j.ModName, $j.Name, $j.PackageName) | Where-Object { $_ } | Select-Object -First 1
    [pscustomobject]@{
        packageName = [string]$j.PackageName
        name        = [string]$name
        version     = [string]$j.Version
        author      = [string]$j.Author
        isServer    = ($raw -match '"IsServer"\s*:\s*true')
    }
}

function Get-Mods {
    $active = Get-ActiveMods
    $root = Get-WorkshopRoot
    if (-not (Test-Path $root)) { return }
    foreach ($d in Get-ChildItem $root -Directory) {
        if (-not (Test-Path (Join-Path $d.FullName 'Info.json'))) { continue }
        $m = Read-ModInfo $d.FullName
        $m | Add-Member folder $d.Name
        $m | Add-Member enabled ($active -contains $m.packageName)
        $m
    }
}

function Find-ModFolder($packageName) {
    $root = Get-WorkshopRoot
    if (-not (Test-Path $root)) { return }
    foreach ($d in Get-ChildItem $root -Directory) {
        $info = Join-Path $d.FullName 'Info.json'
        if ((Test-Path $info) -and (Read-ModInfo $d.FullName).packageName -eq $packageName) { return $d.FullName }
    }
}

function Expand-Upload([byte[]]$bytes, $fileName, $dest) {
    $ext = [IO.Path]::GetExtension($fileName).ToLower()
    if ($ext -notin '.zip', '.rar', '.7z') { throw "Unsupported file type '$ext'. Upload a .zip, .rar, or .7z" }
    New-Item -ItemType Directory -Force $dest | Out-Null
    $arc = Join-Path (Split-Path $dest) "upload$ext"
    [IO.File]::WriteAllBytes($arc, $bytes)
    # Windows' bsdtar reads zip, rar, and 7z, and refuses absolute or ../ paths
    $out = & "$env:windir\System32\tar.exe" -xf $arc -C $dest 2>&1 | Out-String
    Remove-Item $arc -Force
    if ($LASTEXITCODE -ne 0) { throw "Could not extract $fileName (is the download complete?): $($out.Trim())" }
    if (-not (Get-ChildItem $dest -Recurse -File)) { throw "$fileName is empty (the download may be incomplete)" }
}

function Install-OfficialMod($info) {
    $m = Read-ModInfo $info.Directory.FullName
    if (-not $m.packageName) { throw 'Info.json has no PackageName' }
    $root = Get-WorkshopRoot
    New-Item -ItemType Directory -Force $root | Out-Null
    $existing = Find-ModFolder $m.packageName
    if ($existing) { Remove-Item $existing -Recurse -Force }
    Copy-Item $info.Directory.FullName (Join-Path $root ($m.packageName -replace '[^A-Za-z0-9_.-]', '_')) -Recurse
    $m
}

# ---------- Manual mods (Nexus / Vortex archives without Info.json) ----------
function Get-ManualMods { if (Test-Path $ManualFile) { $p = ConvertFrom-Json (Get-Content $ManualFile -Raw); $p } }
function Save-ManualMods($mods) { ConvertTo-Json -InputObject @($mods) -Depth 6 | Set-Content $ManualFile -Encoding UTF8 }

function Get-Ue4ssModsDir {
    # UE4SS 2.x kept mods in Win64\Mods; 3.x and later use Win64\ue4ss\Mods
    if ((Test-Path "$Win64\Mods\mods.txt") -and -not (Test-Path "$Win64\ue4ss")) { "$Win64\Mods" } else { "$Win64\ue4ss\Mods" }
}
function Test-Ue4ss { Test-Path "$Win64\dwmapi.dll" }
function Test-PalSchema { Test-Path "$(Get-Ue4ssModsDir)\PalSchema\dlls" }

function Get-FriendlyName($fileName) {
    $base = [IO.Path]::GetFileNameWithoutExtension($fileName)
    # Strip Nexus/Vortex suffixes like "-375-1-12-1707402968" or " 1672 6 2026-07-10T16-39Z 5V0tE6o4G"
    if ($base -match '^(.*?)[- ]\d+[- ][\d.]+') { $base = $Matches[1] }
    $base.Trim(' -')
}

function Get-ManualPlan($stage) {
    $files = @(Get-ChildItem $stage -Recurse -File | ForEach-Object { $_.FullName.Substring($stage.Length + 1).Replace('\', '/') })
    $modsDir = Get-Ue4ssModsDir
    $core = $files | Where-Object { $_ -match '(?i)(^|/)dwmapi\.dll$' } | Select-Object -First 1
    $corePrefix = if ($core) { $core.Substring(0, $core.Length - 'dwmapi.dll'.Length) } else { $null }
    # A Lua mod is any folder holding enabled.txt or Scripts/main.lua
    $luaRoots = @($files | ForEach-Object { if ($_ -match '(?i)^(.*?)/(enabled\.txt|Scripts/main\.lua)$') { $Matches[1] } } | Sort-Object -Unique)
    $plan = @(); $ignored = @(); $types = @{}
    foreach ($f in $files) {
        $low = $f.ToLower()
        $dest = $null
        if ($null -ne $corePrefix -and $f.StartsWith($corePrefix)) {
            $dest = Join-Path $Win64 $f.Substring($corePrefix.Length); $types['UE4SS core'] = 1
        } elseif ($low -match 'binaries/win64/(ue4ss/)?mods/') {
            $rest = $f.Substring($low.IndexOf('mods/', $low.IndexOf('binaries/win64/')) + 5)
            $dest = Join-Path $modsDir $rest
            $types[$(if ($rest -match '(?i)^palschema/') { 'PalSchema' } else { 'Lua' })] = 1
        } elseif ($low -match 'content/paks/') {
            $rest = $f.Substring($low.IndexOf('content/paks/') + 13)
            $dest = Join-Path $Paks $rest
            $types[$(if ($rest -match '(?i)^logicmods/') { 'LogicMods' } else { 'Pak' })] = 1
        } elseif ($lua = $luaRoots | Where-Object { $f.StartsWith("$_/") } | Select-Object -First 1) {
            $dest = Join-Path $modsDir ((Split-Path $lua -Leaf) + '/' + $f.Substring($lua.Length + 1)); $types['Lua'] = 1
        } elseif ($low -match '\.(pak|ucas|utoc)$') {
            $leaf = Split-Path $f -Leaf
            # Blueprint (LogicMods) paks are named without the _P suffix that ~mods paks need
            $isLogic = $low -match '(^|/)logicmods/' -or [IO.Path]::GetFileNameWithoutExtension($leaf) -notmatch '_P$'
            if ($isLogic) { $dest = Join-Path "$Paks\LogicMods" $leaf; $types['LogicMods'] = 1 }
            else { $dest = Join-Path "$Paks\~mods" $leaf; $types['Pak'] = 1 }
        }
        if (-not $dest) { $ignored += $f; continue }
        $dest = [IO.Path]::GetFullPath($dest.Replace('/', '\'))
        if (-not $dest.StartsWith($PalDir, [StringComparison]::OrdinalIgnoreCase)) { $ignored += $f; continue }
        $plan += [pscustomobject]@{ src = $f; dest = $dest }
    }
    $needs = @()
    if (-not $types['UE4SS core'] -and ($types['Lua'] -or $types['LogicMods'] -or $types['PalSchema'])) { $needs += 'UE4SS' }
    if ($types['PalSchema'] -and -not ($plan | Where-Object { $_.dest -match '\\PalSchema\\dlls\\' })) { $needs += 'PalSchema' }
    [pscustomobject]@{ files = $plan; ignored = $ignored; types = @($types.Keys | Sort-Object); needs = $needs }
}

function Install-ManualMod($xdir, $fileName) {
    $id = ([IO.Path]::GetFileNameWithoutExtension($fileName) -replace '[^A-Za-z0-9_.-]', '_')
    if ($id.Length -gt 60) { $id = $id.Substring(0, 60) }
    $plan = Get-ManualPlan $xdir
    if (-not $plan.files.Count) { throw "Nothing to install: no .pak files, Lua mods, or UE4SS files found in $fileName" }
    New-Item -ItemType Directory -Force $ModStore | Out-Null
    $stage = Join-Path $ModStore $id
    $mods = @(Get-ManualMods)
    $old = $mods | Where-Object id -eq $id
    $stale = @()
    if ($old) {
        # A re-upload replaces the mod; files the new version no longer has get cleaned up on apply
        $newDests = @($plan.files | ForEach-Object dest)
        $stale = @($old.files | ForEach-Object dest | Where-Object { $_ -notin $newDests })
        $mods = @($mods | Where-Object id -ne $id)
    }
    if (Test-Path $stage) { Remove-Item $stage -Recurse -Force }
    Move-Item $xdir $stage
    $entry = [pscustomobject]@{
        id = $id; name = (Get-FriendlyName $fileName); file = $fileName; types = $plan.types; needs = $plan.needs
        files = @($plan.files); ignored = @($plan.ignored).Count; enabled = [bool]($old -and $old.enabled); removed = $false
        removeFiles = $stale; added = (Get-Date).ToString('yyyy-MM-dd HH:mm')
    }
    Save-ManualMods (@($mods) + $entry)
    if (-not (Get-ServerProc)) { Invoke-ManualApply }
    $entry
}

function Remove-EmptyParents($dir) {
    $stop = @($PalDir, $Win64, $Paks, "$Paks\~mods", "$Paks\LogicMods", (Get-Ue4ssModsDir), "$PalDir\Pal", "$PalDir\Pal\Binaries", "$PalDir\Pal\Content")
    while ($dir -and $dir.StartsWith($PalDir, [StringComparison]::OrdinalIgnoreCase) -and $dir -notin $stop -and (Test-Path $dir) -and -not (Get-ChildItem $dir -Force)) {
        Remove-Item $dir -Force
        $dir = Split-Path $dir
    }
}

function Set-Ue4ssHeadless {
    # The UE4SS GUI console can crash a server that has no desktop session
    foreach ($ini in "$Win64\ue4ss\UE4SS-settings.ini", "$Win64\UE4SS-settings.ini") {
        if (-not (Test-Path $ini)) { continue }
        $text = Get-Content $ini -Raw
        $new = $text -replace '(?m)^(GuiConsoleEnabled|GuiConsoleVisible)\s*=\s*\d', '$1 = 0'
        if ($new -ne $text) { Set-Content $ini $new -NoNewline; Write-Log 'UE4SS GUI console disabled' }
    }
}

function Invoke-ManualApply {
    $mods = @(Get-ManualMods)
    if (-not $mods.Count) { return }
    $keep = @()
    foreach ($m in $mods) {
        foreach ($p in @($m.removeFiles)) { if ($p -and (Test-Path $p)) { Remove-Item $p -Force; Remove-EmptyParents (Split-Path $p) } }
        $m.removeFiles = @()
        $stage = Join-Path $ModStore $m.id
        foreach ($f in @($m.files)) {
            if ($m.enabled -and -not $m.removed) {
                $src = Join-Path $stage $f.src
                # Skip unchanged files so restarts stay fast and edited UE4SS configs aren't reverted
                if ((Test-Path $f.dest) -and (Get-Item $f.dest).Length -eq (Get-Item $src).Length) { continue }
                New-Item -ItemType Directory -Force (Split-Path $f.dest) | Out-Null
                Copy-Item $src $f.dest -Force
            } elseif (Test-Path $f.dest) {
                Remove-Item $f.dest -Force
                Remove-EmptyParents (Split-Path $f.dest)
            }
        }
        if ($m.enabled -and -not $m.removed -and ($m.types -contains 'UE4SS core')) { Set-Ue4ssHeadless }
        if ($m.removed) { Remove-Item $stage -Recurse -Force -ErrorAction SilentlyContinue; Write-Log "manual mod removed $($m.id)" }
        else { $keep += $m }
    }
    Save-ManualMods $keep
}

function Get-ManualView {
    $ue4ss = Test-Ue4ss
    $palschema = Test-PalSchema
    foreach ($m in @(Get-ManualMods)) {
        $deployed = @($m.files | Where-Object { Test-Path $_.dest }).Count -eq @($m.files).Count
        [pscustomobject]@{
            id = $m.id; name = $m.name; file = $m.file; types = @($m.types); fileCount = @($m.files).Count; ignored = $m.ignored
            enabled = $m.enabled; removed = $m.removed; pending = ($m.removed -or ($m.enabled -ne $deployed)); note = [string]$m.note
            needs = @(@($m.needs) | ForEach-Object { [pscustomobject]@{ name = $_; ok = $(if ($_ -eq 'UE4SS') { $ue4ss } else { $palschema }) } })
        }
    }
}

function Set-ManualMod($id, $change) {
    $mods = @(Get-ManualMods)
    $m = $mods | Where-Object id -eq $id
    if (-not $m) { throw "Unknown mod $id" }
    & $change $m
    Save-ManualMods $mods
    if (-not (Get-ServerProc)) { Invoke-ManualApply }
}

# ---------- HTTP ----------
function Send($ctx, $code, $type, [byte[]]$bytes) {
    $r = $ctx.Response
    $r.StatusCode = $code; $r.ContentType = $type; $r.ContentLength64 = $bytes.Length
    $r.OutputStream.Write($bytes, 0, $bytes.Length); $r.OutputStream.Close()
}
function Send-Json($ctx, $code, $obj) { Send $ctx $code 'application/json; charset=utf-8' ([Text.Encoding]::UTF8.GetBytes((ConvertTo-Json -InputObject $obj -Depth 6 -Compress))) }
function Read-Body($req) { $ms = New-Object IO.MemoryStream; $req.InputStream.CopyTo($ms); , $ms.ToArray() }
function Read-JsonBody($req) { [Text.Encoding]::UTF8.GetString((Read-Body $req)) | ConvertFrom-Json }

function Test-Auth($req) {
    $h = $req.Headers['Authorization']
    if (-not $h -or -not $h.StartsWith('Basic ')) { return $false }
    $pw = Get-AdminPassword
    if (-not $pw) { return $false }
    try { $dec = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($h.Substring(6))) } catch { return $false }
    $dec -ceq "admin:$pw"
}

function Handle($ctx) {
    $req = $ctx.Request
    if (-not (Test-Auth $req)) {
        if ($req.Headers['Authorization']) { Start-Sleep -Milliseconds 800 }
        $ctx.Response.AddHeader('WWW-Authenticate', 'Basic realm="Palworld Panel"')
        Send $ctx 401 'text/plain' ([Text.Encoding]::UTF8.GetBytes('Login required (user: admin, password: AdminPassword)'))
        return
    }
    $route = "$($req.HttpMethod) $($req.Url.AbsolutePath)"
    # Custom header blocks cross-site form posts
    if ($req.HttpMethod -eq 'POST' -and $req.Headers['X-Panel'] -ne '1') { Send-Json $ctx 403 @{ error = 'Missing X-Panel header' }; return }

    switch ($route) {
        'GET /' { Send $ctx 200 'text/html; charset=utf-8' ([IO.File]::ReadAllBytes("$Root\index.html")) }
        'GET /api/status' { Send-Json $ctx 200 (Get-Status) }
        'GET /api/players' {
            if (-not (Get-ServerProc)) { Send-Json $ctx 200 @{ players = @(); error = 'Server is not running' }; return }
            if (-not (Test-GameReady)) { Send-Json $ctx 200 @{ players = @(); error = 'Server is still starting' }; return }
            $r = Invoke-PalApi GET 'players' $null
            $ids = @((Get-Allow).players | ForEach-Object { $_.userId })
            $admins = @(Get-Roles | ForEach-Object { ConvertTo-PlayerKey $_.playerId })
            $live = (Get-RolesLive).live
            $players = foreach ($p in @($r.players)) {
                $key = ConvertTo-PlayerKey $p.playerId
                $p | Add-Member allowed ($ids -contains $p.userId)
                $p | Add-Member role $(if ($admins -contains $key) { 'admin' } else { 'player' })
                $p | Add-Member liveAdmin ($live[$key] -eq 'admin') -PassThru
            }
            Send-Json $ctx 200 @{ players = @($players) }
        }
        'GET /api/roles' {
            $l = Get-RolesLive
            Send-Json $ctx 200 @{ admins = @(Get-Roles); scriptActive = $l.active; ue4ss = (Test-Ue4ss); installed = (Test-Path "$(Get-RolesDir)\Scripts\main.lua") }
        }
        'POST /api/roles/set' {
            $b = Read-JsonBody $req
            $fresh = Set-PlayerRole $b.playerId ([string]$b.userId) ([string]$b.name) ([string]$b.role)
            $msg = if (-not (Test-Ue4ss)) { 'Saved, but UE4SS is not installed, so roles cannot be applied in game.' }
                   elseif ($fresh -and (Get-ServerProc)) { 'Saved. Restart the server once to load the roles script; after that, changes apply within 5 seconds.' }
                   else { 'Saved. Applies in game within 5 seconds.' }
            Send-Json $ctx 200 @{ message = $msg }
        }
        'GET /api/allow' {
            $a = Get-Allow
            Send-Json $ctx 200 @{ enforce = $a.enforce; players = @($a.players); blocked = @($script:Blocked.Values | Sort-Object at -Descending) }
        }
        'POST /api/allow/add' { $b = Read-JsonBody $req; Add-Allow ([string]$b.userId).Trim() ([string]$b.name); Send-Json $ctx 200 @{ ok = $true } }
        'POST /api/allow/remove' {
            $b = Read-JsonBody $req
            $a = Get-Allow
            Save-Allow $a.enforce @($a.players | Where-Object { $_.userId -ne $b.userId })
            Write-Log "allowlist removed $($b.userId)"
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/allow/enforce' {
            $b = Read-JsonBody $req
            $a = Get-Allow
            if ($b.enabled -and -not @($a.players).Count) { throw 'Approve at least yourself before turning the allow list on' }
            Save-Allow ([bool]$b.enabled) $a.players
            Write-Log "allowlist enforce=$([bool]$b.enabled)"
            Send-Json $ctx 200 @{ ok = $true }
        }
        { $_ -in 'POST /api/announce', 'POST /api/kick', 'POST /api/ban', 'POST /api/unban', 'POST /api/save' } {
            $b = Read-JsonBody $req
            $name = $route.Substring('POST /api/'.Length)
            $payload = switch ($name) {
                'announce' { @{ message = [string]$b.message } }
                'unban'    { @{ userid = [string]$b.userid } }
                'save'     { $null }
                default    { @{ userid = [string]$b.userid; message = [string]$b.message } }
            }
            Invoke-PalApi POST $name $payload | Out-Null
            Write-Log "$name $($payload | ConvertTo-Json -Compress)"
            if ($name -in 'ban', 'unban') { Set-RosterFlag ([string]$b.userid) 'banned' ($name -eq 'ban') }
            Send-Json $ctx 200 @{ ok = $true }
        }
        'GET /api/roster' { Send-Json $ctx 200 @{ players = @(Get-RosterView); events = @(Get-PlayerEvents) } }
        'POST /api/roster/note' {
            $b = Read-JsonBody $req
            $e = $script:Roster[[string]$b.playerId]
            if (-not $e) { throw 'Unknown player' }
            $e.note = ([string]$b.note).Substring(0, [Math]::Min(1000, ([string]$b.note).Length))
            Save-Roster
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/roster/forget' {
            # Removes only the panel's history record; the player's save and bans are untouched
            $b = Read-JsonBody $req
            if ($script:OnlineNow.ContainsKey([string]$b.playerId)) { throw 'That player is online right now' }
            [void]$script:Roster.Remove([string]$b.playerId)
            Save-Roster
            Write-Log "forgot player $($b.playerId)"
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/server/start'   { Start-PalServer; Write-Log 'start'; Send-Json $ctx 200 @{ message = 'Server starting. It takes about 30 seconds to come up.' } }
        'POST /api/server/stop'    { Stop-PalServer; Write-Log 'stop'; Send-Json $ctx 200 @{ message = 'Server stopped' } }
        'POST /api/server/restart' { Stop-PalServer; Start-PalServer; Write-Log 'restart'; Send-Json $ctx 200 @{ message = 'Server restarting. It takes about 30 seconds to come up.' } }
        'GET /api/settings' { Send-Json $ctx 200 @{ settings = @(Get-Settings) } }
        'POST /api/settings' {
            $b = Read-JsonBody $req
            $wasRunning = [bool](Get-ServerProc)
            # The server rewrites its ini on shutdown, so stop it before writing
            if ($wasRunning) { Stop-PalServer }
            Save-Settings $b.items
            if ($wasRunning) { Start-PalServer }
            Write-Log 'settings saved'
            Send-Json $ctx 200 @{ message = $(if ($wasRunning) { 'Saved. Server is restarting with the new settings.' } else { 'Saved. Settings apply when the server starts.' }) }
        }
        'GET /api/schedule' {
            $cfg = Get-Schedule
            $state = Get-State
            $results = @{}
            foreach ($j in 'backup', 'check', 'update', 'restart') { if ($state["result_$j"]) { $results[$j] = $state["result_$j"] } }
            Send-Json $ctx 200 @{
                config = $cfg; results = $results; update = $state['update']; running = (Get-RunningJob)
                nasHasPassword = (Test-Path $NasCredFile); backups = @(Get-Backups); backupDir = $BackupDir
                serverTime = (Get-Date).ToString('yyyy-MM-dd HH:mm'); timeZone = (Get-TimeZone).Id
            }
        }
        'POST /api/schedule' { Save-Schedule (Read-JsonBody $req); Write-Log 'schedule saved'; Send-Json $ctx 200 @{ ok = $true } }
        'POST /api/nas' {
            $b = Read-JsonBody $req
            Save-Schedule @{ backup = @{ nasPath = [string]$b.path; nasUser = [string]$b.user } }
            # Encrypted with DPAPI for the SYSTEM account; only this machine's SYSTEM can read it back
            if ($b.password) { ConvertTo-SecureString ([string]$b.password) -AsPlainText -Force | ConvertFrom-SecureString | Set-Content $NasCredFile }
            Write-Log 'NAS settings saved'
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/nas/test' {
            $dest = Connect-Nas
            $probe = Join-Path $dest '.palpanel-write-test'
            Set-Content $probe 'ok'; Remove-Item $probe
            $count = @(Get-ChildItem $dest -Filter 'palworld-*.zip').Count
            Send-Json $ctx 200 @{ message = "Connected to $dest and wrote a test file. $count backup(s) there." }
        }
        'POST /api/jobs/run' { $b = Read-JsonBody $req; Start-PanelJob ([string]$b.job); Send-Json $ctx 200 @{ ok = $true } }
        'GET /api/mods' {
            Send-Json $ctx 200 @{
                globalEnabled = (Get-ModsGlobal); mods = @(Get-Mods); workshopRoot = (Get-WorkshopRoot); defaultRoot = $Workshop
                manual = @(Get-ManualView); ue4ss = (Test-Ue4ss); palschema = (Test-PalSchema); serverRunning = [bool](Get-ServerProc)
            }
        }
        'POST /api/manual/toggle' {
            $b = Read-JsonBody $req
            Set-ManualMod ([string]$b.id) {
                param($m)
                $m.enabled = [bool]$b.enabled
                # Turning a rolled-back mod on again is a deliberate retry, so drop the warning
                if ($b.enabled) { $m | Add-Member -NotePropertyName note -NotePropertyValue '' -Force }
            }
            Write-Log "manual mod $($b.id) enabled=$([bool]$b.enabled)"
            Send-Json $ctx 200 @{ message = $(if (Get-ServerProc) { 'Saved. Restart to apply.' } else { 'Applied.' }) }
        }
        'POST /api/manual/remove' {
            $b = Read-JsonBody $req
            Set-ManualMod ([string]$b.id) { param($m) $m.enabled = $false; $m.removed = $true }
            Send-Json $ctx 200 @{ message = $(if (Get-ServerProc) { 'Will be removed at the next restart.' } else { 'Removed.' }) }
        }
        'POST /api/mods/root' {
            $b = Read-JsonBody $req
            $path = ([string]$b.path).Trim()
            if ($path -and -not (Test-Path $path -PathType Container)) { throw "Folder not found: $path" }
            # Blank means the server's default Mods\Workshop folder
            $lines = @(Get-ModLines | Where-Object { $_ -notmatch '^WorkshopRootDir=' })
            $out = foreach ($l in $lines) { $l; if ($l -match '^\[PalModSettings\]') { "WorkshopRootDir=$path" } }
            [IO.File]::WriteAllLines($ModIni, [string[]]$out, (New-Object System.Text.UTF8Encoding($false)))
            Write-Log "workshop root set to '$path'"
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/mods/upload' {
            $fileName = [Uri]::UnescapeDataString([string]$req.Headers['X-Filename'])
            if (-not $fileName) { $fileName = 'upload.zip' }
            $fileName = Split-Path $fileName -Leaf
            $tmp = Join-Path $env:TEMP ('palup_' + [guid]::NewGuid())
            try {
                Expand-Upload (Read-Body $req) $fileName "$tmp\x"
                $info = Get-ChildItem "$tmp\x" -Recurse -Filter Info.json | Sort-Object { $_.FullName.Length } | Select-Object -First 1
                if ($info) {
                    $m = Install-OfficialMod $info
                    Write-Log "mod installed $($m.packageName) $($m.version)"
                    $msg = "Installed $($m.name) $($m.version). Enable it, then restart."
                    if (-not $m.isServer) { $msg += ' Warning: Info.json does not mark it IsServer, so it may not run on a dedicated server.' }
                    Send-Json $ctx 200 @{ message = $msg; warn = (-not $m.isServer) }
                } else {
                    $m = Install-ManualMod "$tmp\x" $fileName
                    Write-Log "manual mod added $($m.id) types=$($m.types -join ',')"
                    $msg = "Added $($m.name) ($($m.types -join ', ')). Turn it on, then restart."
                    $missing = @($m.needs | Where-Object { ($_ -eq 'UE4SS' -and -not (Test-Ue4ss)) -or ($_ -eq 'PalSchema' -and -not (Test-PalSchema)) })
                    if ($missing) { $msg += " Needs $($missing -join ' and ') installed first." }
                    Send-Json $ctx 200 @{ message = $msg; warn = [bool]$missing }
                }
            } finally { Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue }
        }
        'POST /api/mods/toggle' {
            $b = Read-JsonBody $req
            $active = @(Get-ActiveMods | Where-Object { $_ -ne $b.packageName })
            if ($b.enabled) { $active += [string]$b.packageName }
            Set-ModIni (Get-ModsGlobal) $active
            Send-Json $ctx 200 @{ ok = $true }
        }
        'POST /api/mods/global' { $b = Read-JsonBody $req; Set-ModIni ([bool]$b.enabled) (Get-ActiveMods); Send-Json $ctx 200 @{ ok = $true } }
        'POST /api/mods/delete' {
            $b = Read-JsonBody $req
            $dir = Find-ModFolder ([string]$b.packageName)
            Set-ModIni (Get-ModsGlobal) (Get-ActiveMods | Where-Object { $_ -ne $b.packageName })
            # Steam owns its Workshop folder and would re-download a deleted item, so only disable there
            if ($dir -and (Get-WorkshopRoot) -ne $Workshop) {
                Write-Log "mod disabled (Steam folder) $($b.packageName)"
                Send-Json $ctx 200 @{ message = 'Disabled. This mod lives in a Steam Workshop folder, so unsubscribe in Steam to delete its files.' }
                return
            }
            if ($dir) { Remove-Item $dir -Recurse -Force }
            Write-Log "mod removed $($b.packageName)"
            Send-Json $ctx 200 @{ ok = $true; message = 'Removed. Restart to apply.' }
        }
        default { Send-Json $ctx 404 @{ error = 'Not found' } }
    }
}

if ($Job) { Invoke-PanelJob $Job; exit }

try { Initialize-Roster } catch { Write-Log "player history load failed: $($_.Exception.Message)" }

$listener = New-Object System.Net.HttpListener
$listener.Prefixes.Add("http://+:$Port/")
$listener.Start()
Write-Log "panel listening on port $Port"
$nextCheck = Get-Date
while ($listener.IsListening) {
    $pending = $listener.GetContextAsync()
    # Run the allow list check and the scheduler every 10 seconds while waiting for requests
    while (-not $pending.Wait(1000)) {
        if ((Get-Date) -ge $nextCheck) {
            try { Invoke-AllowCheck } catch { Write-Log "allowlist check failed: $($_.Exception.Message)" }
            try { Invoke-Scheduler } catch { Write-Log "scheduler failed: $($_.Exception.Message)" }
            try { Invoke-BootWatch } catch { Write-Log "boot watch failed: $($_.Exception.Message)" }
            try { Invoke-PlayerTracker } catch { Write-Log "player tracker failed: $($_.Exception.Message)" }
            $nextCheck = (Get-Date).AddSeconds(10)
        }
    }
    $ctx = $pending.Result
    try { Handle $ctx }
    catch {
        Write-Log "error $($ctx.Request.Url.AbsolutePath): $($_.Exception.Message)"
        try { Send-Json $ctx 500 @{ error = $_.Exception.Message } } catch {}
    }
}
