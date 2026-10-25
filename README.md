# PalPanel

A free, open-source, self-hosted admin panel for Palworld dedicated servers. One small program, no database server, no dependencies: download it, run it, open your browser.

![Dashboard](docs/dashboard.jpg)

> **Status: in production, pre-1.0 (Milestone 2 done).** PalPanel has replaced the original PowerShell panel in [`legacy/`](legacy/) on a live Windows server. The systemd, Docker, and plain-process controls are written but not yet tested on real hosts. See [ROADMAP.md](ROADMAP.md) for what's next.

| Players | Mods | Maintenance |
|---|---|---|
| ![Players](docs/players.jpg) | ![Mods](docs/mods.jpg) | ![Maintenance](docs/maintenance.jpg) |
| **Settings** | **Users** | **Audit log** |
| ![Settings](docs/settings.jpg) | ![Users](docs/users.jpg) | ![Audit log](docs/audit.jpg) |

## Features

- **Dashboard:** live server FPS, frame time, memory, players, in-game day, bases; start, stop, and restart that save the world and warn players first, and run in the background so the panel never freezes.
- **Players:** online list with platform badges; announce, kick, ban, unban; history for everyone who has played (first/last seen, playtime, sessions, level, names used, private notes) and a join/leave log.
- **Allow list:** Palworld has no whitelist, so PalPanel kicks unapproved players within seconds and lists them for one-click approval.
- **In-game admins:** mark players Admin and a small UE4SS script gives them Palworld's admin rights (the same as `/AdminPassword`) every time they join.
- **Mods:** upload Nexus/Vortex `.zip`, `.rar`, or `.7z` files as downloaded; PalPanel places each file by layout (paks, LogicMods, Lua, UE4SS, PalSchema), installs only while the server is stopped, and a startup watchdog turns off newly enabled mods that hang the server. Workshop packages (`Info.json`) work too.
- **Maintenance:** daily restart with in-game warnings, nightly backups with retention and a copy to an SMB share (NAS), and SteamCMD update checks that can install updates automatically.
- **Settings:** every `PalWorldSettings.ini` option as a grouped, searchable form. Saving validates first, restarts a running server to apply, and keeps a `.bak` copy.
- **Accounts and roles:** separate logins with **Owner**, **Admin**, **Moderator**, and **Viewer** roles. Passwords are bcrypt-hashed; sessions use HttpOnly cookies with CSRF protection; repeated failed sign-ins are locked out.
- **Audit log:** every sign-in and admin action, who did it, when, and from which IP, searchable.
- **Runs anywhere:** Windows (scheduled task), Linux (systemd), Docker, or a plain process.

| Role | Can |
|---|---|
| Viewer | See status, players, and running jobs |
| Moderator | + announce, kick, ban, unban, save the world; approve or remove players on the allow list; player history and notes |
| Admin | + start/stop/restart, settings, mods, maintenance (schedule, backups, updates, NAS), in-game admin roles, allow-list enforcement, forget a player, audit log |
| Owner | + manage PalPanel user accounts |

Every account can change its own password.

## Quick start

1. Build the binary for your platform (see [Building](#building); there are no published releases yet).
2. Run it once. It writes `palpanel.json` with defaults for your platform; check `server.palDir` and `server.control`, then run it again.
3. In `PalWorldSettings.ini`, set `RESTAPIEnabled=True` and an `AdminPassword`, then restart the game server.
4. Open `http://<server>:8090`. The first visit asks for the **setup token** that PalPanel printed in its log (also in `data/setup-token.txt`, deleted once used) and creates your Owner account.

For in-game admin roles and Lua/UE4SS mods, install UE4SS for Palworld on the server (`dwmapi.dll` and `ue4ss/` in `Pal/Binaries/Win64`). PalPanel installs its roles script into it. Everything else works without UE4SS.

### Command line

| Command | What |
|---|---|
| `palpanel -config palpanel.json` | Run the panel (the config is created with defaults if missing) |
| `-log palpanel.log` | Append the log to a file instead of the console (use this for services) |
| `-version` | Print the version |
| `palpanel -config palpanel.json passwd <username>` | Reset a password and re-enable the account |
| `palpanel -config palpanel.json import-legacy <dir>` | Import the PowerShell panel's data |

### Running as a service

**Windows** (elevated PowerShell): a startup scheduled task running as SYSTEM, which can control the game server's task.

```powershell
$dir = 'C:\ProgramData\PalPanel'   # palpanel.exe and palpanel.json live here
$action = New-ScheduledTaskAction -Execute "$dir\palpanel.exe" -Argument "-config `"$dir\palpanel.json`" -log `"$dir\palpanel.log`"" -WorkingDirectory $dir
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName PalPanel -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) -Settings $settings -User SYSTEM -RunLevel Highest
Start-ScheduledTask PalPanel
```

The data folder holds the database and the NAS key, so limit `C:\ProgramData\PalPanel` to SYSTEM and Administrators (`icacls $dir /inheritance:r /grant 'SYSTEM:(OI)(CI)F' /grant 'Administrators:(OI)(CI)F'`).

**Linux** (systemd): run PalPanel as the same user as the game server, or as root if it controls a systemd unit.

```ini
# /etc/systemd/system/palpanel.service
[Unit]
Description=PalPanel
After=network-online.target

[Service]
ExecStart=/opt/palpanel/palpanel -config /opt/palpanel/palpanel.json
WorkingDirectory=/opt/palpanel
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl enable --now palpanel
```

### Upgrading

Stop the service, replace the binary, and start it again (`Stop-ScheduledTask PalPanel` / `Start-ScheduledTask PalPanel`, or `systemctl restart palpanel`). Database migrations run on start. The game server keeps running.

### Config

```json
{
  "listen": ":8090",
  "dataDir": "data",
  "cookieSecure": false,
  "trustProxy": false,
  "backupDir": "",
  "server": {
    "palDir": "C:\\Program Files (x86)\\Steam\\steamapps\\common\\PalServer",
    "control": "windows-task",
    "taskName": "PalworldServer",
    "processName": "PalServer-Win64-Shipping-Cmd.exe",
    "gamePort": 8211,
    "restUrl": "http://127.0.0.1:8212",
    "stopWaitSeconds": 60
  }
}
```

| `server.control` | Needs | Starts/stops with |
|---|---|---|
| `windows-task` | `taskName` | `schtasks /Run` / `/End` |
| `systemd` | `serviceName` | `systemctl start` / `stop` |
| `docker` | `container` | `docker start` / `stop` |
| `process` | `command` (array), optional `workDir` | launches the command itself |

`dataDir` and relative paths are resolved next to the config file. `backupDir` defaults to `data/backups`.

Set `cookieSecure: true` when serving over HTTPS, and `trustProxy: true` only behind a proxy or tunnel you control (it trusts `CF-Connecting-IP` / `X-Forwarded-For` for client IPs).

### What's in the data folder

| Path | What |
|---|---|
| `palpanel.db` | Users, sessions, audit log, jobs, allow list, player history, schedule (SQLite) |
| `mod-store/` | Uploaded mod archives and their extracted files |
| `backups/` | World backups (unless `backupDir` is set) |
| `steamcmd/` | SteamCMD, downloaded on the first update check |
| `secret.key` | Encrypts the NAS password; back it up with the database |
| `setup-token.txt` | First-run token; removed once the Owner account exists |

### Coming from the PowerShell panel?

```bash
palpanel -config palpanel.json import-legacy C:\PalPanel
```

This copies the allow list, admins, player history, activity log, schedule, and manual mods (with their files). Re-enter the NAS password afterwards. Disable the old panel's task so the two don't fight over the port; its files can stay for rollback.

### Locked out?

```bash
palpanel -config palpanel.json passwd <username>
```

## Security notes

- Keep the panel on a private network (LAN, Tailscale) or behind a reverse proxy or tunnel with HTTPS, ideally with an access policy such as Cloudflare Access. Don't port-forward it.
- Keep Palworld's REST API port (8212) closed to the network; PalPanel talks to it on localhost.

## Building

Requires Go 1.27+. No C compiler needed.

```bash
go test ./...
go build -trimpath -o palpanel ./cmd/palpanel
```

`scripts/build.sh` cross-compiles release binaries for Windows and Linux (amd64 and arm64) into `dist/`.

To preview the UI without a server, serve `internal/web/static/` and open `index.html?demo`.

## Layout

| Path | What |
|---|---|
| `cmd/palpanel` | Entry point |
| `internal/api` | HTTP API, auth middleware, handlers |
| `internal/auth` | Roles, password hashing, tokens, login throttling |
| `internal/store` | SQLite storage and migrations |
| `internal/server` | Starting, stopping, and inspecting the game server per platform |
| `internal/palworld` | Palworld REST API client |
| `internal/settings` | `PalWorldSettings.ini` parsing and writing |
| `internal/config` | `palpanel.json` loading and defaults |
| `internal/jobs` | Background jobs (one at a time) with progress |
| `internal/players` | Allow list, player history, in-game roles |
| `internal/ue4ss` | UE4SS detection and the roles Lua script |
| `internal/mods` | Archive extraction, placement plans, manual and Workshop mods |
| `internal/maint` | Schedule, backups, NAS (SMB) copy, SteamCMD updates |
| `internal/monitor` | Background loop: player tracking, allow list, boot watchdog, schedule |
| `internal/legacy` | `import-legacy` |
| `internal/web/static` | The web UI (embedded into the binary) |
| `legacy/` | The original PowerShell panel |

## License

[AGPL-3.0](LICENSE). You can use, modify, and self-host PalPanel freely; if you offer a modified version as a service, you must share your changes.

PalPanel is a community project and is not affiliated with Pocketpair. Palworld is a trademark of Pocketpair, Inc.
