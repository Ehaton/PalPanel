package mods

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Official mods are Workshop packages with an Info.json, loaded by Palworld's own mod
// loader from WorkshopRootDir and switched on in Mods/PalModSettings.ini.

// ModIni is the official loader's settings file.
func (m *Manager) ModIni() string { return filepath.Join(m.UE.PalDir, "Mods", "PalModSettings.ini") }

// DefaultWorkshopRoot is where the server looks when WorkshopRootDir is blank.
func (m *Manager) DefaultWorkshopRoot() string { return filepath.Join(m.UE.PalDir, "Mods", "Workshop") }

func (m *Manager) iniLines() []string {
	data, err := os.ReadFile(m.ModIni())
	if err != nil {
		return []string{"[PalModSettings]"}
	}
	// Older copies of this file were written with a UTF-8 BOM, which would hide the section header
	text := strings.TrimPrefix(string(data), string(rune(0xFEFF)))
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

// writeIni saves without a BOM and with CRLF, matching the file the server generates.
func (m *Manager) writeIni(lines []string) error {
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if err := os.MkdirAll(filepath.Dir(m.ModIni()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(m.ModIni(), []byte(strings.Join(lines, "\r\n")+"\r\n"), 0o644)
}

// GlobalEnabled reads bGlobalEnableMod.
func (m *Manager) GlobalEnabled() bool {
	for _, l := range m.iniLines() {
		if strings.EqualFold(strings.TrimSpace(l), "bGlobalEnableMod=True") {
			return true
		}
	}
	return false
}

// ActivePackages reads the ActiveModList entries.
func (m *Manager) ActivePackages() []string {
	var out []string
	for _, l := range m.iniLines() {
		if v, ok := strings.CutPrefix(l, "ActiveModList="); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// SetModIni rewrites bGlobalEnableMod and ActiveModList, keeping other lines.
func (m *Manager) SetModIni(global bool, active []string) error {
	var out []string
	seen := map[string]bool{}
	for _, l := range m.iniLines() {
		if strings.HasPrefix(l, "ActiveModList=") || strings.HasPrefix(l, "bGlobalEnableMod=") {
			continue
		}
		out = append(out, l)
		if strings.TrimSpace(l) == "[PalModSettings]" {
			out = append(out, fmt.Sprintf("bGlobalEnableMod=%s", map[bool]string{true: "True", false: "False"}[global]))
			for _, a := range active {
				if !seen[a] {
					out = append(out, "ActiveModList="+a)
					seen[a] = true
				}
			}
		}
	}
	return m.writeIni(out)
}

// WorkshopRoot honors WorkshopRootDir (e.g. Steam's workshop/content/1623730) like the server does.
func (m *Manager) WorkshopRoot() string {
	for _, l := range m.iniLines() {
		if v, ok := strings.CutPrefix(l, "WorkshopRootDir="); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return m.DefaultWorkshopRoot()
}

// SetWorkshopRoot sets WorkshopRootDir; blank means the server's default folder.
func (m *Manager) SetWorkshopRoot(p string) error {
	if p != "" {
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			return fmt.Errorf("folder not found: %s", p)
		}
	}
	var out []string
	for _, l := range m.iniLines() {
		if strings.HasPrefix(l, "WorkshopRootDir=") {
			continue
		}
		out = append(out, l)
		if strings.TrimSpace(l) == "[PalModSettings]" {
			out = append(out, "WorkshopRootDir="+p)
		}
	}
	return m.writeIni(out)
}

// Package is a Workshop package as the UI shows it.
type Package struct {
	PackageName string `json:"packageName"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Author      string `json:"author"`
	IsServer    bool   `json:"isServer"`
	Folder      string `json:"folder"`
	Enabled     bool   `json:"enabled"`
}

var isServerRe = regexp.MustCompile(`"IsServer"\s*:\s*true`)

// ReadInfo parses a package's Info.json.
func ReadInfo(infoPath string) (Package, error) {
	raw, err := os.ReadFile(infoPath)
	if err != nil {
		return Package{}, err
	}
	var j struct {
		ModName, Name, PackageName, Author string
		Version                            any
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return Package{}, fmt.Errorf("Info.json: %w", err)
	}
	p := Package{PackageName: j.PackageName, Name: firstNonEmpty(j.ModName, j.Name, j.PackageName), Author: j.Author,
		IsServer: isServerRe.Match(raw), Folder: filepath.Base(filepath.Dir(infoPath))}
	if j.Version != nil {
		p.Version = fmt.Sprint(j.Version)
	}
	return p, nil
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// Packages lists Workshop packages in the Workshop folder.
func (m *Manager) Packages() []Package {
	active := map[string]bool{}
	for _, a := range m.ActivePackages() {
		active[a] = true
	}
	out := []Package{}
	dirs, _ := os.ReadDir(m.WorkshopRoot())
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		p, err := ReadInfo(filepath.Join(m.WorkshopRoot(), d.Name(), "Info.json"))
		if err != nil {
			continue
		}
		p.Enabled = active[p.PackageName]
		out = append(out, p)
	}
	return out
}

func (m *Manager) packageDir(packageName string) string {
	for _, p := range m.Packages() {
		if p.PackageName == packageName {
			return filepath.Join(m.WorkshopRoot(), p.Folder)
		}
	}
	return ""
}

// InstallPackage copies an extracted package (the folder holding Info.json) into the Workshop folder.
func (m *Manager) InstallPackage(infoPath string) (Package, error) {
	p, err := ReadInfo(infoPath)
	if err != nil {
		return p, err
	}
	if p.PackageName == "" {
		return p, fmt.Errorf("Info.json has no PackageName")
	}
	if old := m.packageDir(p.PackageName); old != "" {
		os.RemoveAll(old)
	}
	dest := filepath.Join(m.WorkshopRoot(), idUnsafe.ReplaceAllString(p.PackageName, "_"))
	return p, copyTree(filepath.Dir(infoPath), dest)
}

// SetPackageEnabled adds or removes a package from ActiveModList.
func (m *Manager) SetPackageEnabled(packageName string, on bool) error {
	var active []string
	for _, a := range m.ActivePackages() {
		if a != packageName {
			active = append(active, a)
		}
	}
	if on {
		active = append(active, packageName)
	}
	return m.SetModIni(m.GlobalEnabled(), active)
}

// DeletePackage turns a package off and deletes its folder, unless the folder belongs to
// Steam (which would re-download it); then it's only turned off. Returns a message.
func (m *Manager) DeletePackage(packageName string) (string, error) {
	if err := m.SetPackageEnabled(packageName, false); err != nil {
		return "", err
	}
	dir := m.packageDir(packageName)
	if dir != "" && filepath.Clean(m.WorkshopRoot()) != filepath.Clean(m.DefaultWorkshopRoot()) {
		return "Disabled. This mod lives in a Steam Workshop folder, so unsubscribe in Steam to delete its files.", nil
	}
	if dir != "" {
		os.RemoveAll(dir)
	}
	return "Removed. Restart to apply.", nil
}
