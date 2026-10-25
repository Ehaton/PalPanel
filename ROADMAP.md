# PalPanel roadmap

PalPanel is a self-hosted, open-source (AGPL-3.0) admin panel for Palworld dedicated servers. It is being rebuilt from the original PowerShell panel (`legacy/`) into a single Go program that runs on Windows, Linux, and Docker. The legacy panel keeps working until PalPanel reaches feature parity.

Status: ✅ done · 🚧 in progress · ⬜ planned

## Milestone 1: Foundation (Go core)
- ✅ Single Go binary with the web UI embedded; config file with detected defaults
- ✅ SQLite storage with versioned migrations
- ✅ Accounts with hashed passwords and roles: Owner, Admin, Moderator, Viewer
- ✅ Session cookies, CSRF protection, login lockout, first-run setup with a one-time token
- ✅ Audit log: who did what, when, from where
- ✅ Background jobs with progress, so restarts never freeze the panel
- ✅ Server control backends: Windows scheduled task (tested on a live server); systemd, Docker, and plain process (written, not yet tested on real hosts)
- ✅ Core features: status, players, announce, kick/ban/unban, save, start/stop/restart, settings editor
- ✅ Cross-platform builds (Windows, Linux amd64/arm64)
- ⬜ Dockerfile, Windows service and systemd installers

## Milestone 2: Parity with the legacy panel
- ✅ Allow list with auto-kick and one-click approval
- ✅ Player roles (in-game admin via the PalPanel roles script for UE4SS)
- ✅ Player history: first/last seen, playtime, sessions, notes, activity log
- ✅ Mods: .zip/.rar/.7z (pure Go, works on Linux), Workshop packages, staged installs, startup watchdog with rollback
- ✅ Maintenance: daily restart with warnings, backups with NAS copy (pure-Go SMB, encrypted password) and retention, SteamCMD updates
- ✅ `palpanel import-legacy` imports the legacy panel's data (tested against a live install)
- ⬜ Switch the production server from the legacy panel to PalPanel

## Milestone 3: Community features
- ⬜ Discord webhooks: joins/leaves, crashes, backups, updates, rollbacks
- ⬜ Discord bot: `/status`, `/players`, join requests that admins approve
- ⬜ Public page: status, player count, mod list, join instructions, client mod list with links to each mod's page
- ⬜ Join request form feeding the allow list

## Milestone 4: Insight
- ⬜ Live map with player positions and bases
- ⬜ History graphs (FPS, players, memory, uptime) and threshold alerts
- ⬜ Save viewer: guilds, bases, Pals, inventories (read-only)
- ⬜ Backup restore, including per-player rollback
- ⬜ Detect and repair the UE4SS duplicate-character bug (`steam_*.sav` beside the real save)

## Milestone 5: Power tools
- ⬜ PalPanel agent (UE4SS Lua): chat log, give items/Pals/XP, teleport, kits, playtime rewards, message of the day
- ⬜ Moderation: ban reasons and temporary bans, warnings, alt detection by shared IP, AFK kick, chat filter, shared ban lists
- ⬜ Mod management: install from Nexus/CurseForge links, update checks, pak conflict detection, profiles, known-bad mod list
- ⬜ Settings presets, validation ranges with help text, change diff, history and rollback, Engine.ini tuning
- ⬜ Multi-server management, cloning, and world transfer
- ⬜ Sign-in through an identity provider (OIDC: Authentik, Cloudflare Access, Discord) and 2FA

## Project
- ⬜ Docs site, contribution guide, issue templates
- ⬜ CI: tests, lint, release builds for Windows/Linux (amd64/arm64), container image
- ⬜ Self-update from releases
- ⬜ Security review before 1.0

PalPanel is a community project and is not affiliated with Pocketpair. Palworld is a trademark of Pocketpair, Inc.
