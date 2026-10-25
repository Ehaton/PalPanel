package maint

import (
	"archive/zip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
)

func TestSecretsRoundTrip(t *testing.T) {
	s := Secrets{KeyFile: filepath.Join(t.TempDir(), "secret.key")}
	sealed, err := s.Seal("hunter22")
	if err != nil || strings.Contains(sealed, "hunter22") {
		t.Fatalf("seal: %v %q", err, sealed)
	}
	if plain, err := s.Open(sealed); err != nil || plain != "hunter22" {
		t.Fatalf("open: %v %q", err, plain)
	}
	other := Secrets{KeyFile: filepath.Join(t.TempDir(), "other.key")}
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("a different key must not decrypt")
	}
}

func TestConfigValidate(t *testing.T) {
	c := DefaultConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.Restart.Time = "25:00"
	if bad.Validate() == nil {
		t.Fatal("bad time accepted")
	}
	bad = c
	bad.Backup.NASPath = "not-a-share"
	if bad.Validate() == nil {
		t.Fatal("bad NAS path accepted")
	}
	if _, share, dir, err := (NAS{Path: `\\192.168.1.171\backups\palworld\nightly`}).parse(); err != nil || share != "backups" || dir != `palworld\nightly` {
		t.Fatalf("parse: %s %s %v", share, dir, err)
	}
}

func TestMakeBackupSkipsSnapshots(t *testing.T) {
	pal := t.TempDir()
	world := filepath.Join(pal, "Pal", "Saved", "SaveGames", "0", "WORLD")
	for _, f := range []string{"Level.sav", "Players/EC30.sav", "backup/world/2026.10.22/Level.sav"} {
		p := filepath.Join(world, filepath.FromSlash(f))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("save"), 0o644)
	}
	cfgDir := filepath.Join(pal, "Pal", "Saved", "Config", "WindowsServer")
	os.MkdirAll(cfgDir, 0o755)
	os.WriteFile(filepath.Join(cfgDir, "PalWorldSettings.ini"), []byte("x"), 0o644)
	cfg := config.Defaults().Server
	cfg.PalDir, cfg.Control, cfg.Command = pal, "process", []string{"none"}
	mgr, _ := server.NewManager(cfg)
	s := &Service{Mgr: mgr, BackupDir: t.TempDir()}
	out, size, err := s.makeBackup()
	if err != nil || size == 0 {
		t.Fatalf("backup: %v", err)
	}
	r, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	want := "Config/PalWorldSettings.ini,SaveGames/0/WORLD/Level.sav,SaveGames/0/WORLD/Players/EC30.sav"
	if strings.Join(names, ",") != want {
		t.Fatalf("zip has %v", names)
	}
	if b := s.Backups(); len(b) != 1 || !isBackupName(b[0].Name) {
		t.Fatalf("Backups() = %+v", b)
	}
}
