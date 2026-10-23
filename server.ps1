# Palworld web panel. Runs as SYSTEM from the "PalworldPanel" scheduled task (see install.ps1).
# Login: user "admin", password = AdminPassword from PalWorldSettings.ini.
param(
    [string]$PalDir   = 'C:\Program Files (x86)\Steam\steamapps\common\PalServer',
    [string]$TaskName = 'PalworldServer',
    [int]$Port        = 8080,
    [int]$ApiPort     = 8212
)
$ErrorActionPreference = 'Stop'
$Root     = $PSScriptRoot
$IniPath  = "$PalDir\Pal\Saved\Config\WindowsServer\PalWorldSettings.ini"
$ModIni   = "$PalDir\Mods\PalModSettings.ini"
$Workshop = "$PalDir\Mods\Workshop"
$ApiBase  = "http://127.0.0.1:$ApiPort/v1/api"
$AllowFile = "$Root\allowlist.json"
$KickMessage = 'This server is invite-only. Ask the host to approve you, then rejoin.'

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

function Start-PalServer { if (-not (Get-ServerProc)) { Start-ScheduledTask $TaskName } }

function Get-Status {
    $p = Get-ServerProc
    $s = [ordered]@{ running = [bool]$p }
    if ($p) {
        $s.memMB = [int]($p.WorkingSet64 / 1MB)
        $u = (Get-Date) - $p.StartTime
        $s.uptime = '{0}d {1}h {2}m' -f $u.Days, $u.Hours, $u.Minutes
        try { $s.info = Invoke-PalApi GET 'info' $null; $s.metrics = Invoke-PalApi GET 'metrics' $null }
        catch { $s.apiError = $_.Exception.Message }
    }
    $s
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
    if (-not $a.enforce -or -not (Get-ServerProc)) { return }
    $ids = @($a.players | ForEach-Object { $_.userId })
    foreach ($p in @((Invoke-PalApi GET 'players' $null).players)) {
        # Players still loading in can show up without an ID; catch them on the next pass
        if (-not $p.userId -or $ids -contains $p.userId) { continue }
        Invoke-PalApi POST 'kick' @{ userid = $p.userId; message = $KickMessage } | Out-Null
        $script:Blocked[$p.userId] = [pscustomobject]@{ userId = $p.userId; name = $p.name; at = (Get-Date).ToString('yyyy-MM-dd HH:mm') }
        Write-Log "allowlist kicked $($p.name) $($p.userId)"
    }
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
    Set-Content $ModIni $out -Encoding UTF8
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
    if (-not (Test-Path $Workshop)) { return }
    foreach ($d in Get-ChildItem $Workshop -Directory) {
        if (-not (Test-Path (Join-Path $d.FullName 'Info.json'))) { continue }
        $m = Read-ModInfo $d.FullName
        $m | Add-Member folder $d.Name
        $m | Add-Member enabled ($active -contains $m.packageName)
        $m
    }
}

function Find-ModFolder($packageName) {
    foreach ($d in Get-ChildItem $Workshop -Directory) {
        $info = Join-Path $d.FullName 'Info.json'
        if ((Test-Path $info) -and (Read-ModInfo $d.FullName).packageName -eq $packageName) { return $d.FullName }
    }
}

function Install-ModZip([byte[]]$bytes) {
    $tmp = Join-Path $env:TEMP ('palmod_' + [guid]::NewGuid())
    New-Item -ItemType Directory $tmp | Out-Null
    try {
        [IO.File]::WriteAllBytes("$tmp\upload.zip", $bytes)
        Expand-Archive "$tmp\upload.zip" "$tmp\x"
        $info = Get-ChildItem "$tmp\x" -Recurse -Filter Info.json | Sort-Object { $_.FullName.Length } | Select-Object -First 1
        if (-not $info) { throw 'No Info.json in the zip, so this is not a Palworld mod package' }
        $m = Read-ModInfo $info.Directory.FullName
        if (-not $m.packageName) { throw 'Info.json has no PackageName' }
        New-Item -ItemType Directory -Force $Workshop | Out-Null
        $existing = Find-ModFolder $m.packageName
        if ($existing) { Remove-Item $existing -Recurse -Force }
        Copy-Item $info.Directory.FullName (Join-Path $Workshop ($m.packageName -replace '[^A-Za-z0-9_.-]', '_')) -Recurse
        $m
    } finally { Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue }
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
            $r = Invoke-PalApi GET 'players' $null
            $ids = @((Get-Allow).players | ForEach-Object { $_.userId })
            $players = foreach ($p in @($r.players)) { $p | Add-Member allowed ($ids -contains $p.userId) -PassThru }
            Send-Json $ctx 200 @{ players = @($players) }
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
        'GET /api/mods' { Send-Json $ctx 200 @{ globalEnabled = (Get-ModsGlobal); mods = @(Get-Mods) } }
        'POST /api/mods/upload' {
            $m = Install-ModZip (Read-Body $req)
            Write-Log "mod installed $($m.packageName) $($m.version)"
            $msg = "Installed $($m.name) $($m.version). Enable it, then restart."
            if (-not $m.isServer) { $msg += ' Warning: Info.json does not mark it IsServer, so it may not run on a dedicated server.' }
            Send-Json $ctx 200 @{ message = $msg; mod = $m }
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
            if ($dir) { Remove-Item $dir -Recurse -Force }
            Set-ModIni (Get-ModsGlobal) (Get-ActiveMods | Where-Object { $_ -ne $b.packageName })
            Write-Log "mod removed $($b.packageName)"
            Send-Json $ctx 200 @{ ok = $true }
        }
        default { Send-Json $ctx 404 @{ error = 'Not found' } }
    }
}

$listener = New-Object System.Net.HttpListener
$listener.Prefixes.Add("http://+:$Port/")
$listener.Start()
Write-Log "panel listening on port $Port"
$nextCheck = Get-Date
while ($listener.IsListening) {
    $pending = $listener.GetContextAsync()
    # Run the allow list check every 10 seconds while waiting for requests
    while (-not $pending.Wait(1000)) {
        if ((Get-Date) -ge $nextCheck) {
            try { Invoke-AllowCheck } catch { Write-Log "allowlist check failed: $($_.Exception.Message)" }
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
