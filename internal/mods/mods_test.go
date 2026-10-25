package mods

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	f.Close()
}

func TestExtractRejectsEscapes(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"../evil.txt", "a/../../evil.txt"} {
		arc := filepath.Join(dir, "bad.zip")
		writeZip(t, arc, map[string]string{bad: "x"})
		if err := Extract(arc, "bad.zip", filepath.Join(dir, "out")); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); err == nil {
		t.Fatal("file escaped the destination")
	}
	if err := Extract(filepath.Join(dir, "bad.zip"), "x.exe", dir); err == nil {
		t.Fatal("unsupported extension accepted")
	}
}

func fakeServer(t *testing.T) ue4ss.Paths {
	pal := t.TempDir()
	os.MkdirAll(filepath.Join(pal, "Pal", "Binaries", "Win64"), 0o755)
	os.MkdirAll(filepath.Join(pal, "Pal", "Content", "Paks"), 0o755)
	return ue4ss.For(pal)
}

func planFor(t *testing.T, ue ue4ss.Paths, files map[string]string) Plan {
	stage := t.TempDir()
	for name, body := range files {
		p := filepath.Join(stage, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	return MakePlan(stage, ue)
}

func rel(ue ue4ss.Paths, p string) string {
	r, _ := filepath.Rel(ue.PalDir, p)
	return filepath.ToSlash(r)
}

func TestPlanLayouts(t *testing.T) {
	ue := fakeServer(t)
	cases := []struct {
		name  string
		files map[string]string
		want  map[string]string // src -> dest relative to PalDir
		types string
		needs string
	}{
		{"pak", map[string]string{"All Storage Slots x10_P.pak": "x"},
			map[string]string{"All Storage Slots x10_P.pak": "Pal/Content/Paks/~mods/All Storage Slots x10_P.pak"}, "Pak", ""},
		{"logic pak without _P", map[string]string{"FastTravelFromAnywhere.pak": "x"},
			map[string]string{"FastTravelFromAnywhere.pak": "Pal/Content/Paks/LogicMods/FastTravelFromAnywhere.pak"}, "LogicMods", "UE4SS"},
		{"lua folder", map[string]string{"NoFoodDecay/enabled.txt": "", "NoFoodDecay/Scripts/main.lua": "x"},
			map[string]string{"NoFoodDecay/Scripts/main.lua": "Pal/Binaries/Win64/ue4ss/Mods/NoFoodDecay/Scripts/main.lua"}, "Lua", "UE4SS"},
		{"full paths", map[string]string{"Pal/Binaries/Win64/Mods/DekModConfigMenu/Scripts/main.lua": "x", "Pal/Content/Paks/LogicMods/DekModConfigMenu_P.pak": "x"},
			map[string]string{"Pal/Content/Paks/LogicMods/DekModConfigMenu_P.pak": "Pal/Content/Paks/LogicMods/DekModConfigMenu_P.pak",
				"Pal/Binaries/Win64/Mods/DekModConfigMenu/Scripts/main.lua": "Pal/Binaries/Win64/ue4ss/Mods/DekModConfigMenu/Scripts/main.lua"}, "LogicMods,Lua", "UE4SS"},
		{"ue4ss core", map[string]string{"dwmapi.dll": "x", "ue4ss/UE4SS.dll": "x", "ue4ss/Mods/mods.txt": ""},
			map[string]string{"dwmapi.dll": "Pal/Binaries/Win64/dwmapi.dll", "ue4ss/UE4SS.dll": "Pal/Binaries/Win64/ue4ss/UE4SS.dll"}, "UE4SS core", ""},
		{"palschema mod", map[string]string{"Pal/Binaries/Win64/ue4ss/Mods/PalSchema/mods/Eyes/appearance/e.json": "{}", "Pal/Content/Paks/~mods/Eyes_P.pak": "x"},
			map[string]string{"Pal/Content/Paks/~mods/Eyes_P.pak": "Pal/Content/Paks/~mods/Eyes_P.pak"}, "Pak,PalSchema", "UE4SS,PalSchema"},
		{"readme ignored", map[string]string{"readme.txt": "x", "Mod_P.pak": "x"}, map[string]string{"Mod_P.pak": "Pal/Content/Paks/~mods/Mod_P.pak"}, "Pak", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planFor(t, ue, c.files)
			got := map[string]string{}
			for _, f := range p.Files {
				got[f.Src] = rel(ue, f.Dest)
			}
			for src, dest := range c.want {
				if got[src] != dest {
					t.Errorf("%s -> %q, want %q", src, got[src], dest)
				}
			}
			if strings.Join(p.Types, ",") != c.types || strings.Join(p.Needs, ",") != c.needs {
				t.Errorf("types %v needs %v, want %s / %s", p.Types, p.Needs, c.types, c.needs)
			}
		})
	}
}

func TestFriendlyName(t *testing.T) {
	cases := map[string]string{
		"Better Riding (Ground Mounts)-375-1-12-1707402968.zip":              "Better Riding (Ground Mounts)",
		"All Storage Slots x10 1672 6 2026-07-10T16-39Z 5V0tE6o4G.rar":       "All Storage Slots x10",
		"Pal Analyzer 0.87 (STEAM) 336 0.87 2026-09-23T21-14Z 8MdSwXzGI.zip": "Pal Analyzer 0.87 (STEAM)",
		"UE4SS-Palworld.zip": "UE4SS-Palworld",
	}
	for in, want := range cases {
		if got := FriendlyName(in); got != want {
			t.Errorf("FriendlyName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestManualInstallApplyRemove(t *testing.T) {
	ue := fakeServer(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := &Manager{Store: st, UE: ue, StoreDir: t.TempDir()}
	ctx := context.Background()
	arc := filepath.Join(t.TempDir(), "Cool Mod-12-1-0-1700000000.zip")
	writeZip(t, arc, map[string]string{"CoolMod_P.pak": "pakdata"})
	f, _ := os.Open(arc)
	dir, err := Upload(f, filepath.Base(arc))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	mod, err := m.InstallManual(ctx, filepath.Join(dir, "x"), filepath.Base(arc))
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(ue.Paks(), "~mods", "CoolMod_P.pak")
	if mod.Name != "Cool Mod" || mod.Enabled {
		t.Fatalf("mod = %+v", mod)
	}
	m.SetEnabled(ctx, mod.ID, true)
	m.Apply(ctx)
	if b, _ := os.ReadFile(dest); string(b) != "pakdata" {
		t.Fatal("enabled mod not deployed")
	}
	views, _ := m.Views(ctx)
	if len(views) != 1 || views[0].Pending {
		t.Fatalf("views = %+v", views)
	}
	m.SetEnabled(ctx, mod.ID, false)
	m.Apply(ctx)
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("disabled mod still deployed")
	}
	if _, err := os.Stat(filepath.Join(ue.Paks(), "~mods")); err != nil {
		t.Fatal("pruning removed the game's ~mods folder")
	}
	m.RollBack(ctx, []string{mod.ID}, "hung")
	m.MarkRemoved(ctx, mod.ID)
	m.Apply(ctx)
	if list, _ := st.ListManualMods(ctx); len(list) != 0 {
		t.Fatal("removed mod still listed")
	}
}

func TestModIniRoundTrip(t *testing.T) {
	ue := fakeServer(t)
	m := &Manager{UE: ue}
	os.MkdirAll(filepath.Dir(m.ModIni()), 0o755)
	os.WriteFile(m.ModIni(), []byte("\xEF\xBB\xBF[PalModSettings]\r\nbGlobalEnableMod=False\r\nWorkshopRootDir=\r\nConfigVersion=1.0\r\n"), 0o644)
	if err := m.SetModIni(true, []string{"A", "B", "A"}); err != nil {
		t.Fatal(err)
	}
	if !m.GlobalEnabled() || strings.Join(m.ActivePackages(), ",") != "A,B" {
		t.Fatalf("global %v active %v", m.GlobalEnabled(), m.ActivePackages())
	}
	data, _ := os.ReadFile(m.ModIni())
	if strings.HasPrefix(string(data), "\xEF\xBB\xBF") || !strings.Contains(string(data), "ConfigVersion=1.0\r\n") {
		t.Fatalf("expected no BOM, CRLF endings, and other lines kept: %q", data)
	}
	root := t.TempDir()
	if err := m.SetWorkshopRoot(root); err != nil || m.WorkshopRoot() != root {
		t.Fatalf("workshop root %q %v", m.WorkshopRoot(), err)
	}
	m.SetWorkshopRoot("")
	if m.WorkshopRoot() != m.DefaultWorkshopRoot() {
		t.Fatal("blank root should mean the default")
	}
}

// TestRealArchives checks placement against real Nexus/Vortex downloads when
// PALPANEL_MOD_SAMPLES points at a folder of them.
func TestRealArchives(t *testing.T) {
	dir := os.Getenv("PALPANEL_MOD_SAMPLES")
	if dir == "" {
		t.Skip("set PALPANEL_MOD_SAMPLES to a folder of mod archives")
	}
	ue := fakeServer(t)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".zip" && ext != ".rar" && ext != ".7z" {
			continue
		}
		f, _ := os.Open(filepath.Join(dir, e.Name()))
		tmp, err := Upload(f, e.Name())
		f.Close()
		if err != nil {
			t.Logf("%-45s %v", FriendlyName(e.Name()), err)
			continue
		}
		p := MakePlan(filepath.Join(tmp, "x"), ue)
		first := ""
		if len(p.Files) > 0 {
			first = rel(ue, p.Files[0].Dest)
		}
		t.Logf("%-45s [%s] needs:%s files:%d ignored:%d -> %s", FriendlyName(e.Name()), strings.Join(p.Types, ","), strings.Join(p.Needs, ","), len(p.Files), len(p.Ignored), first)
		os.RemoveAll(tmp)
	}
}
