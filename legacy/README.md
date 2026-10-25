# Legacy PowerShell panel

> This is the original Windows-only panel that PalPanel replaces. It still works and runs in production until PalPanel reaches parity (see ../ROADMAP.md).

A self-hosted web panel for a Windows Palworld dedicated server. It is one PowerShell script and one HTML page, with nothing else to install.

![Dashboard](../docs/dashboard.jpg)

## Features

- **Dashboard:** start, stop, and restart (graceful: saves the world and warns players first), save the world, announce to everyone, and live server FPS, frame time, memory, player count, in-game day, and base count.
- **Players:** online list with platform badges, kick and ban with a message, and unban by user ID.
- **Allow list:** Palworld has no whitelist, so the panel checks the player list every 10 seconds and kicks anyone not approved. Blocked players show up for one-click approval.
- **Settings:** every `PalWorldSettings.ini` option as a form, grouped and searchable. Saving stops the server, writes the file (with a `.bak` copy), and starts it again.
- **Mods:** drag-and-drop `.zip` upload. The panel reads `Info.json`, installs to `Mods\Workshop\<PackageName>`, flags mods not marked `IsServer`, and has per-mod and global on/off switches (`PalModSettings.ini`).
- **Maintenance:** a daily restart with in-game warnings (10, 5, and 1 minute; skipped if nobody is online), nightly backups of the world save and config to `C:\PalBackups` with optional copy to an SMB share (NAS) and day-based retention, and a daily SteamCMD update check that can install updates automatically or at the next restart. Jobs run in a separate process so the panel stays responsive.

![Maintenance](../docs/maintenance.jpg)

| Players & allow list | Settings | Mods |
|---|---|---|
| ![Players](../docs/players.jpg) | ![Settings](../docs/settings.jpg) | ![Mods](../docs/mods.jpg) |

## Requirements

- Windows with the Palworld Dedicated Server (Steam app 2394010) installed.
- The server runs from a scheduled task named `PalworldServer` (the panel starts and stops it by that name).
- In `PalWorldSettings.ini`, set `RESTAPIEnabled=True` and an `AdminPassword`.

## Install

From an elevated PowerShell in this folder:

```powershell
.\install.ps1
```

This copies the panel to `C:\PalPanel`, registers a `PalworldPanel` startup task that runs as SYSTEM, opens TCP 8080 on the **Private** firewall profile (Tailscale counts as Private), and blocks the REST API port (8212) from the network. Options:

```powershell
.\install.ps1 -PalDir 'D:\PalServer' -Port 9090 -FirewallProfile Private,Domain
```

Open `http://<server>:8080` and log in as **admin** with your `AdminPassword`.

## Exposing it safely

The panel uses HTTP basic auth. Keep it on a private network (LAN or Tailscale), or publish it through a Cloudflare Tunnel (`http://localhost:8080`) with a Cloudflare Access policy in front. Don't port-forward 8080.

## Preview without a server

Serve the folder and open `index.html?demo`:

```powershell
python -m http.server 8765
```

Demo mode uses sample data and never calls the API.

## Files

| File | Purpose |
|---|---|
| `server.ps1` | HTTP server, REST API proxy, settings and mod file handling, allow list enforcement |
| `index.html` | The whole UI (no build step, no external requests) |
| `install.ps1` | Installs the startup task and firewall rules |
| `allowlist.json` | Created at runtime; approved players (git-ignored) |
| `panel.log` | Created at runtime; admin actions, kicks, and job results (git-ignored) |
| `schedule.json`, `schedule-state.json` | Created at runtime; maintenance settings and last results (git-ignored) |
| `nas.cred` | Created at runtime; NAS password encrypted with Windows DPAPI for the SYSTEM account (git-ignored) |

## Backups to a NAS

On the Maintenance tab, set the share folder (for example `\\192.168.1.171\backups\palworld`), a NAS user with write access, and its password, then click **Test connection**. The password is encrypted with DPAPI and can only be decrypted by SYSTEM on that machine. Backups are named `palworld-YYYY-MM-DD_HHmmss.zip` and contain the current world from `SaveGames\` (without Palworld's own rolling `backup` snapshots) plus the server's config files. To restore, stop the server and copy `SaveGames\` back into `Pal\Saved\`.

## Mods

### Manual mods (Nexus / Vortex downloads)

Upload the `.zip`, `.rar`, or `.7z` exactly as downloaded. The panel extracts it with Windows' built-in `tar` and places files by layout:

| Archive contains | Installed to | Needs |
|---|---|---|
| `dwmapi.dll` + `ue4ss\` (UE4SS itself) | `Pal\Binaries\Win64\` (GUI console turned off for headless servers) | — |
| a folder with `enabled.txt` or `Scripts\main.lua` | `Pal\Binaries\Win64\ue4ss\Mods\<folder>\` | UE4SS |
| `.pak` files | `Pal\Content\Paks\~mods\` | — |
| `LogicMods\*.pak` | `Pal\Content\Paks\LogicMods\` | UE4SS |
| `Pal\Binaries\...` or `Pal\Content\...` paths | the same paths under the server | depends |
| `ue4ss\Mods\PalSchema\mods\...` | PalSchema mods folder | UE4SS + PalSchema |

Archives are kept in `mod-store\`, and files are copied in or removed only while the server is stopped (the next start or restart), so nothing is locked mid-game. For Lua mods, upload [UE4SS for Palworld](https://github.com/UE4SS-RE/RE-UE4SS/releases) (`UE4SS-Palworld.zip`) first.

Visual or UI mods (lighting, maps, graphics, HUD) only do anything on each player's own PC. Mods that add buildings or items generally need to be on every player's client too, and console players can't install mods.

### Official loader (Workshop packages with Info.json)

Palworld's official mod loader (Windows server only) reads `Mods\PalModSettings.ini` at startup and installs every enabled package from the Workshop folder into the game folder according to its `Info.json` `InstallRule` types (Paks, Lua, LogicMods, UE4SS, PalSchema). Only rules marked `"IsServer": true` apply to a dedicated server, and Lua/LogicMods mods also need the UE4SS core package enabled.

The **Workshop folder** setting on the Mods tab sets `WorkshopRootDir`. The simplest setup is to subscribe to mods in the Steam client on the server machine and point this at `C:\Program Files (x86)\Steam\steamapps\workshop\content\1623730`. Mods there are listed automatically; Remove only disables them, because Steam owns those files.

`examples/PanelLoaderTest` is a harmless package (a text file of type Paks) for checking the upload and enable flow. In testing, a hand-made package uploaded this way was not deployed by the loader (no `Mods\ManagedMods` entry), so the loader may only install items that came from Steam Workshop. Test with a real Workshop item before relying on uploads.

## Game updates

Updates use [SteamCMD](https://developer.valvesoftware.com/wiki/SteamCMD), which the panel downloads to `C:\steamcmd` on first use and checks for Valve's signature. If the Steam client also manages the server install, both can update it; the panel reads whichever manifest has the newer build.

## Server performance tweak

Palworld's dedicated server is capped at about 60 FPS. These lines at the end of `Pal\Saved\Config\WindowsServer\Engine.ini` (edit with the server stopped) raised it to about 112 FPS on a 4-core VM:

```ini
[/Script/OnlineSubsystemUtils.IpNetDriver]
NetServerMaxTickRate=120
LanServerMaxTickRate=120
MaxClientRate=104857600
MaxInternetClientRate=104857600

[/Script/Engine.Engine]
bUseFixedFrameRate=False
bSmoothFrameRate=True
SmoothedFrameRateRange=(LowerBound=(Type=Inclusive,Value=30.000000),UpperBound=(Type=Exclusive,Value=120.000000))
NetClientTicksPerSecond=120

[/Script/Engine.Player]
ConfiguredInternetSpeed=104857600
ConfiguredLanSpeed=104857600
```
