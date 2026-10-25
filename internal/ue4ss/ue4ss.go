// Package ue4ss locates UE4SS in a server install and manages the PalPanel roles script.
package ue4ss

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Paths describes where UE4SS lives for one server install.
type Paths struct {
	PalDir   string
	Binaries string // Pal/Binaries/Win64 or Pal/Binaries/Linux
}

// For finds the server's binaries folder.
func For(palDir string) Paths {
	p := Paths{PalDir: palDir, Binaries: filepath.Join(palDir, "Pal", "Binaries", "Win64")}
	if _, err := os.Stat(p.Binaries); err != nil {
		if linux := filepath.Join(palDir, "Pal", "Binaries", "Linux"); dirExists(linux) {
			p.Binaries = linux
		}
	}
	return p
}

// Paks is Pal/Content/Paks.
func (p Paths) Paks() string { return filepath.Join(p.PalDir, "Pal", "Content", "Paks") }

// ModsDir is where UE4SS loads mods from: ue4ss/Mods on 3.x+, Mods on 2.x.
func (p Paths) ModsDir() string {
	legacy := filepath.Join(p.Binaries, "Mods")
	if fileExists(filepath.Join(legacy, "mods.txt")) && !dirExists(filepath.Join(p.Binaries, "ue4ss")) {
		return legacy
	}
	return filepath.Join(p.Binaries, "ue4ss", "Mods")
}

// Installed reports whether UE4SS's loader is present.
func (p Paths) Installed() bool {
	return fileExists(filepath.Join(p.Binaries, "dwmapi.dll")) || fileExists(filepath.Join(p.Binaries, "ue4ss", "libUE4SS.so"))
}

// PalSchemaInstalled reports whether the PalSchema mod's DLLs are present.
func (p Paths) PalSchemaInstalled() bool {
	return dirExists(filepath.Join(p.ModsDir(), "PalSchema", "dlls"))
}

// SetHeadless turns off UE4SS's GUI console, which can crash a server with no desktop session.
func (p Paths) SetHeadless() (changed bool) {
	re := regexp.MustCompile(`(?m)^(GuiConsoleEnabled|GuiConsoleVisible)\s*=\s*\d`)
	for _, ini := range []string{filepath.Join(p.Binaries, "ue4ss", "UE4SS-settings.ini"), filepath.Join(p.Binaries, "UE4SS-settings.ini")} {
		data, err := os.ReadFile(ini)
		if err != nil {
			continue
		}
		out := re.ReplaceAllString(string(data), "$1 = 0")
		if out != string(data) {
			os.WriteFile(ini, []byte(out), 0o644)
			changed = true
		}
	}
	return changed
}

func fileExists(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }
func dirExists(p string) bool  { st, err := os.Stat(p); return err == nil && st.IsDir() }

// ---------- roles script ----------

// Palworld has no admin list; admin is PalPlayerController.bAdmin, the flag /AdminPassword sets.
// This UE4SS script sets it for every player listed in admins.txt, re-applying on each join,
// and only revokes admin it granted itself so /AdminPassword logins keep working.
const rolesLua = `-- Managed by PalPanel. Grants in-game admin (the flag /AdminPassword sets)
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
`

// RolesDir is the roles script's mod folder (shared with the legacy panel's script).
func (p Paths) RolesDir() string { return filepath.Join(p.ModsDir(), "PalPanelRoles") }

// InstallRoles writes the script and the admin list. fresh reports a new or changed
// script, which needs one server restart to load; admin list changes apply live.
func (p Paths) InstallRoles(adminIDs []string) (fresh bool, err error) {
	if !p.Installed() {
		return false, nil
	}
	dir := p.RolesDir()
	if err := os.MkdirAll(filepath.Join(dir, "Scripts"), 0o755); err != nil {
		return false, err
	}
	lua := strings.ReplaceAll(rolesLua, "__DIR__", filepath.ToSlash(dir)+"/")
	main := filepath.Join(dir, "Scripts", "main.lua")
	if cur, err := os.ReadFile(main); err != nil || string(cur) != lua {
		if err := os.WriteFile(main, []byte(lua), 0o644); err != nil {
			return false, err
		}
		fresh = true
	}
	if !fileExists(filepath.Join(dir, "enabled.txt")) {
		os.WriteFile(filepath.Join(dir, "enabled.txt"), nil, 0o644)
	}
	return fresh, os.WriteFile(filepath.Join(dir, "admins.txt"), []byte(strings.Join(adminIDs, "\n")), 0o644)
}

// RolesInstalled reports whether the script is on disk.
func (p Paths) RolesInstalled() bool {
	return fileExists(filepath.Join(p.RolesDir(), "Scripts", "main.lua"))
}

// RolesLive reads the script's status file: active is false when it's stale (not loaded),
// and live maps player IDs to "admin" or "player" for everyone online.
func (p Paths) RolesLive() (active bool, live map[string]string) {
	live = map[string]string{}
	f, err := os.Open(filepath.Join(p.RolesDir(), "status.txt"))
	if err != nil {
		return false, live
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return false, live
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(sc.Text()), 10, 64)
	active = err == nil && time.Since(time.Unix(ts, 0)) < 30*time.Second
	for sc.Scan() {
		if id, role, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok {
			live[id] = role
		}
	}
	return active, live
}
