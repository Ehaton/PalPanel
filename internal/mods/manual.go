package mods

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

// Manager installs and applies mods for one server.
type Manager struct {
	Store *store.Store
	UE    ue4ss.Paths
	// StoreDir keeps each manual mod's extracted files so it can be turned off and on again.
	StoreDir string
	mu       sync.Mutex
}

var idUnsafe = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// Upload extracts an uploaded archive into a fresh temp folder; the caller removes it.
func Upload(r io.Reader, fileName string) (dir string, err error) {
	tmp, err := os.MkdirTemp("", "palpanel-upload-")
	if err != nil {
		return "", err
	}
	arc := filepath.Join(tmp, "upload"+strings.ToLower(filepath.Ext(fileName)))
	f, err := os.Create(arc)
	if err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	_, err = io.Copy(f, io.LimitReader(r, 2<<30))
	f.Close()
	if err == nil {
		err = Extract(arc, fileName, filepath.Join(tmp, "x"))
	}
	os.Remove(arc)
	if err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return tmp, nil
}

// FindInfoJSON returns the shallowest Info.json in dir, or "".
func FindInfoJSON(dir string) string {
	best := ""
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.EqualFold(fi.Name(), "Info.json") && (best == "" || len(p) < len(best)) {
			best = p
		}
		return nil
	})
	return best
}

// InstallManual stages an extracted archive as a manual mod (off by default, or keeping
// its previous on/off state when re-uploaded). Files are copied in by Apply.
func (m *Manager) InstallManual(ctx context.Context, extracted, fileName string) (store.ManualMod, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := idUnsafe.ReplaceAllString(strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName)), "_")
	if len(id) > 60 {
		id = id[:60]
	}
	plan := MakePlan(extracted, m.UE)
	if len(plan.Files) == 0 {
		return store.ManualMod{}, fmt.Errorf("nothing to install: no .pak files, Lua mods, or UE4SS files found in %s", fileName)
	}
	mod := store.ManualMod{ID: id, Name: FriendlyName(fileName), File: fileName, Types: plan.Types, Needs: plan.Needs,
		Files: plan.Files, Ignored: len(plan.Ignored)}
	if old, err := m.Store.GetManualMod(ctx, id); err == nil {
		// A re-upload replaces the mod; files the new version dropped are cleaned up on apply
		mod.Enabled, mod.AddedAt = old.Enabled, old.AddedAt
		keep := map[string]bool{}
		for _, f := range plan.Files {
			keep[f.Dest] = true
		}
		for _, f := range old.Files {
			if !keep[f.Dest] {
				mod.RemoveFiles = append(mod.RemoveFiles, f.Dest)
			}
		}
	}
	stage := filepath.Join(m.StoreDir, id)
	os.RemoveAll(stage)
	if err := os.MkdirAll(m.StoreDir, 0o755); err != nil {
		return mod, err
	}
	if err := os.Rename(extracted, stage); err != nil {
		if err := copyTree(extracted, stage); err != nil {
			return mod, err
		}
	}
	return mod, m.Store.PutManualMod(ctx, mod)
}

// SetEnabled turns a manual mod on or off; turning it on clears any rollback note.
func (m *Manager) SetEnabled(ctx context.Context, id string, on bool) error {
	mod, err := m.Store.GetManualMod(ctx, id)
	if err != nil {
		return fmt.Errorf("unknown mod %s", id)
	}
	mod.Enabled = on
	if on {
		mod.Note = ""
	}
	return m.Store.PutManualMod(ctx, mod)
}

// MarkRemoved schedules a manual mod's files and stored copy for deletion on the next apply.
func (m *Manager) MarkRemoved(ctx context.Context, id string) error {
	mod, err := m.Store.GetManualMod(ctx, id)
	if err != nil {
		return fmt.Errorf("unknown mod %s", id)
	}
	mod.Enabled, mod.Removed = false, true
	return m.Store.PutManualMod(ctx, mod)
}

// RollBack turns mods off and records why on each.
func (m *Manager) RollBack(ctx context.Context, ids []string, note string) error {
	for _, id := range ids {
		mod, err := m.Store.GetManualMod(ctx, id)
		if err != nil {
			continue
		}
		mod.Enabled, mod.Note = false, note
		if err := m.Store.PutManualMod(ctx, mod); err != nil {
			return err
		}
	}
	return nil
}

// Apply copies enabled mods' files into the game and removes disabled ones. Run it only
// while the server is stopped: Windows locks loaded .pak files.
func (m *Manager) Apply(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.Store.ListManualMods(ctx)
	if err != nil {
		return err
	}
	for _, mod := range list {
		for _, p := range mod.RemoveFiles {
			m.removeFile(p)
		}
		mod.RemoveFiles = nil
		stage := filepath.Join(m.StoreDir, mod.ID)
		for _, f := range mod.Files {
			if mod.Enabled && !mod.Removed {
				src := filepath.Join(stage, filepath.FromSlash(f.Src))
				// Skip unchanged files so restarts stay fast and edited UE4SS configs aren't reverted
				if sameSize(src, f.Dest) {
					continue
				}
				if err := copyFile(src, f.Dest); err != nil {
					log.Printf("mod %s: %v", mod.ID, err)
				}
			} else {
				m.removeFile(f.Dest)
			}
		}
		if mod.Enabled && !mod.Removed && contains(mod.Types, "UE4SS core") {
			m.UE.SetHeadless()
		}
		if mod.Removed {
			os.RemoveAll(stage)
			m.Store.DeleteManualMod(ctx, mod.ID)
			continue
		}
		m.Store.PutManualMod(ctx, mod)
	}
	return nil
}

func (m *Manager) removeFile(p string) {
	if !within(m.UE.PalDir, p) {
		return
	}
	if err := os.Remove(p); err != nil {
		return
	}
	// Prune folders the mod left empty, stopping at the game's own folders
	stop := map[string]bool{}
	for _, d := range []string{m.UE.PalDir, m.UE.Binaries, m.UE.Paks(), filepath.Join(m.UE.Paks(), "~mods"), filepath.Join(m.UE.Paks(), "LogicMods"),
		m.UE.ModsDir(), filepath.Join(m.UE.PalDir, "Pal"), filepath.Join(m.UE.PalDir, "Pal", "Binaries"), filepath.Join(m.UE.PalDir, "Pal", "Content")} {
		stop[filepath.Clean(d)] = true
	}
	for dir := filepath.Dir(p); within(m.UE.PalDir, dir) && !stop[filepath.Clean(dir)]; dir = filepath.Dir(dir) {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 || os.Remove(dir) != nil {
			break
		}
	}
}

// ManualView is a mod as the UI shows it.
type ManualView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	File      string   `json:"file"`
	Types     []string `json:"types"`
	FileCount int      `json:"fileCount"`
	Ignored   int      `json:"ignored"`
	Enabled   bool     `json:"enabled"`
	Removed   bool     `json:"removed"`
	Pending   bool     `json:"pending"`
	Note      string   `json:"note"`
	Needs     []Need   `json:"needs"`
}

// Need is a requirement and whether it's met.
type Need struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// Views lists manual mods with whether each has changes waiting for a restart.
func (m *Manager) Views(ctx context.Context) ([]ManualView, error) {
	list, err := m.Store.ListManualMods(ctx)
	if err != nil {
		return nil, err
	}
	ue, ps := m.UE.Installed(), m.UE.PalSchemaInstalled()
	out := []ManualView{}
	for _, mod := range list {
		deployed := true
		for _, f := range mod.Files {
			if _, err := os.Stat(f.Dest); err != nil {
				deployed = false
				break
			}
		}
		v := ManualView{ID: mod.ID, Name: mod.Name, File: mod.File, Types: mod.Types, FileCount: len(mod.Files), Ignored: mod.Ignored,
			Enabled: mod.Enabled, Removed: mod.Removed, Pending: mod.Removed || mod.Enabled != deployed, Note: mod.Note, Needs: []Need{}}
		for _, n := range mod.Needs {
			v.Needs = append(v.Needs, Need{Name: n, OK: (n == "UE4SS" && ue) || (n == "PalSchema" && ps)})
		}
		out = append(out, v)
	}
	return out, nil
}

// EnabledIDs lists manual mods that are on.
func (m *Manager) EnabledIDs(ctx context.Context) ([]string, error) {
	list, err := m.Store.ListManualMods(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, mod := range list {
		if mod.Enabled && !mod.Removed {
			ids = append(ids, mod.ID)
		}
	}
	return ids, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sameSize(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && sa.Size() == sb.Size()
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}
