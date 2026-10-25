# PalPanel

A free, open-source, self-hosted admin panel for Palworld dedicated servers. One small program, no database server, no dependencies: download it, run it, open your browser.

![Dashboard](docs/dashboard.jpg)

> **Status: early development (Milestone 2 done).** PalPanel now matches the original PowerShell panel in [`legacy/`](legacy/); see [ROADMAP.md](ROADMAP.md) for what's next.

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
| Viewer | See status and players |
| Moderator | + announce, kick, ban, unban, save the world |
| Admin | + start/stop/restart, edit settings, read the audit log |
| Owner | + manage user accounts |

## Quick start

1. Download the binary for your platform from the releases page (or build it, below).
2. Run it once. It writes `palpanel.json` with defaults for your platform; check `server.palDir` and `server.control`, then run it again.
3. In `PalWorldSettings.ini`, set `RESTAPIEnabled=True` and an `AdminPassword`, then restart the game server.
4. Open `http://<server>:8090`. The first visit asks for the **setup token** that PalPanel printed in its log (also in `data/setup-token.txt`) and creates your Owner account.

### Config

```json
{
  "listen": ":8090",
  "dataDir": "data",
  "cookieSecure": false,
  "trustProxy": false,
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

Set `cookieSecure: true` when serving over HTTPS, and `trustProxy: true` only behind a proxy or tunnel you control (it trusts `CF-Connecting-IP` / `X-Forwarded-For` for client IPs).

### Coming from the PowerShell panel?

```bash
palpanel -config palpanel.json import-legacy C:\PalPanel
```

This copies the allow list, admins, player history, activity log, schedule, and manual mods (with their files). Re-enter the NAS password afterwards.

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
| `internal/web/static` | The web UI (embedded into the binary) |
| `legacy/` | The original PowerShell panel |

## License

[AGPL-3.0](LICENSE). You can use, modify, and self-host PalPanel freely; if you offer a modified version as a service, you must share your changes.

PalPanel is a community project and is not affiliated with Pocketpair. Palworld is a trademark of Pocketpair, Inc.
