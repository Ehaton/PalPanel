package mods

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

// Plan says where each file in an extracted manual-mod archive goes.
type Plan struct {
	Files   []store.ModFile
	Ignored []string
	Types   []string
	Needs   []string
}

var (
	luaRootRe = regexp.MustCompile(`(?i)^(.*?)/(enabled\.txt|Scripts/main\.lua)$`)
	binModsRe = regexp.MustCompile(`binaries/win64/(ue4ss/)?mods/`)
	pakExtRe  = regexp.MustCompile(`\.(pak|ucas|utoc)$`)
)

// MakePlan maps files by layout:
//   - dwmapi.dll and everything beside it: UE4SS itself, into the binaries folder
//   - .../Binaries/Win64/(ue4ss/)Mods/...: into the UE4SS mods folder (Lua or PalSchema)
//   - .../Content/Paks/...: into Paks, keeping subfolders (LogicMods, ~mods)
//   - a folder holding enabled.txt or Scripts/main.lua: a Lua mod
//   - loose .pak/.ucas/.utoc: ~mods, or LogicMods when named without the _P suffix
func MakePlan(stage string, ue ue4ss.Paths) Plan {
	var files []string
	filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(stage, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)

	modsDir, paks := ue.ModsDir(), ue.Paks()
	corePrefix, hasCore := "", false
	for _, f := range files {
		if strings.EqualFold(filepath.Base(f), "dwmapi.dll") {
			corePrefix, hasCore = f[:len(f)-len("dwmapi.dll")], true
			break
		}
	}
	luaRoots := map[string]bool{}
	for _, f := range files {
		if m := luaRootRe.FindStringSubmatch(f); m != nil {
			luaRoots[m[1]] = true
		}
	}

	var plan Plan
	types := map[string]bool{}
	for _, f := range files {
		low := strings.ToLower(f)
		dest := ""
		switch {
		case hasCore && strings.HasPrefix(f, corePrefix):
			dest, types["UE4SS core"] = filepath.Join(ue.Binaries, filepath.FromSlash(f[len(corePrefix):])), true
		case binModsRe.MatchString(low):
			i := strings.Index(low, "binaries/win64/")
			rest := f[i+strings.Index(low[i:], "mods/")+len("mods/"):]
			dest = filepath.Join(modsDir, filepath.FromSlash(rest))
			if strings.HasPrefix(strings.ToLower(rest), "palschema/") {
				types["PalSchema"] = true
			} else {
				types["Lua"] = true
			}
		case strings.Contains(low, "content/paks/"):
			rest := f[strings.Index(low, "content/paks/")+len("content/paks/"):]
			dest = filepath.Join(paks, filepath.FromSlash(rest))
			if strings.HasPrefix(strings.ToLower(rest), "logicmods/") {
				types["LogicMods"] = true
			} else {
				types["Pak"] = true
			}
		case luaRootOf(f, luaRoots) != "":
			root := luaRootOf(f, luaRoots)
			dest, types["Lua"] = filepath.Join(modsDir, filepath.Base(root), filepath.FromSlash(f[len(root)+1:])), true
		case pakExtRe.MatchString(low):
			base := filepath.Base(f)
			stem := strings.TrimSuffix(base, filepath.Ext(base))
			if strings.Contains(low, "logicmods/") || !strings.HasSuffix(stem, "_P") {
				dest, types["LogicMods"] = filepath.Join(paks, "LogicMods", base), true
			} else {
				dest, types["Pak"] = filepath.Join(paks, "~mods", base), true
			}
		}
		if dest == "" || !within(ue.PalDir, dest) {
			plan.Ignored = append(plan.Ignored, f)
			continue
		}
		plan.Files = append(plan.Files, store.ModFile{Src: f, Dest: dest})
	}
	for t := range types {
		plan.Types = append(plan.Types, t)
	}
	sort.Strings(plan.Types)
	if !types["UE4SS core"] && (types["Lua"] || types["LogicMods"] || types["PalSchema"]) {
		plan.Needs = append(plan.Needs, "UE4SS")
	}
	if types["PalSchema"] {
		bundled := false
		for _, f := range plan.Files {
			if strings.Contains(filepath.ToSlash(f.Dest), "/PalSchema/dlls/") {
				bundled = true
			}
		}
		if !bundled {
			plan.Needs = append(plan.Needs, "PalSchema")
		}
	}
	return plan
}

func luaRootOf(f string, roots map[string]bool) string {
	best := ""
	for r := range roots {
		if strings.HasPrefix(f, r+"/") && len(r) > len(best) {
			best = r
		}
	}
	return best
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

var nexusSuffix = regexp.MustCompile(`^(.*?)[- ]\d+[- ][\d.]+`)

// FriendlyName strips Nexus/Vortex suffixes like "-375-1-12-1707402968" or
// " 1672 6 2026-07-10T16-39Z 5V0tE6o4G" from a download's file name.
func FriendlyName(fileName string) string {
	base := strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName))
	if m := nexusSuffix.FindStringSubmatch(base); m != nil {
		base = m[1]
	}
	return strings.Trim(base, " -")
}
