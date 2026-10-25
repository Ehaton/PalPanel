// Package legacy imports data from the original PowerShell panel (C:\PalPanel).
package legacy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/maint"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

// Report summarizes what was imported.
type Report struct{ Lines []string }

func (r *Report) add(format string, args ...any) {
	r.Lines = append(r.Lines, fmt.Sprintf(format, args...))
}

// readJSON loads a PowerShell-written JSON file, which may start with a UTF-8 BOM.
func readJSON(path string, v any) (bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	return true, json.Unmarshal(data, v)
}

// list accepts a JSON array or a single object: Windows PowerShell's ConvertTo-Json
// sometimes writes one-item arrays as a bare object.
type list[T any] []T

func (l *list[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) || len(b) == 0 {
		return nil
	}
	if b[0] == '[' {
		var s []T
		err := json.Unmarshal(b, &s)
		*l = s
		return err
	}
	var one T
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*l = []T{one}
	return nil
}

func parseLocal(layout, v string) int64 {
	if v == "" {
		return 0
	}
	t, err := time.ParseInLocation(layout, v, time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}

func ptr(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

// Import copies everything it finds in dir into st. Safe to run more than once.
func Import(ctx context.Context, dir string, st *store.Store, modStore string) (Report, error) {
	var rep Report

	var allow struct {
		Enforce bool
		Players list[struct{ UserID, Name, Added string }]
	}
	if found, err := readJSON(filepath.Join(dir, "allowlist.json"), &allow); err != nil {
		return rep, fmt.Errorf("allowlist.json: %w", err)
	} else if found {
		for _, p := range allow.Players {
			if p.UserID != "" {
				st.AddAllow(ctx, p.UserID, p.Name, parseLocal("2006-01-02", p.Added))
			}
		}
		st.SetJSON(ctx, "allowlist.enforce", allow.Enforce)
		rep.add("allow list: %d approved, enforcement %v", len(allow.Players), allow.Enforce)
	}

	var roles struct {
		Admins list[struct{ PlayerID, UserID, Name, Added string }]
	}
	if found, err := readJSON(filepath.Join(dir, "roles.json"), &roles); err != nil {
		return rep, fmt.Errorf("roles.json: %w", err)
	} else if found {
		for _, a := range roles.Admins {
			st.SetAdmin(ctx, store.Admin{PlayerID: players.Key(a.PlayerID), UserID: a.UserID, Name: a.Name, AddedAt: parseLocal("2006-01-02", a.Added)}, true)
		}
		rep.add("admins: %d", len(roles.Admins))
	}

	var roster list[struct {
		PlayerID, UserID, Name, IP, Note string
		Names                            list[string]
		FirstSeen, LastSeen              string
		PlayMinutes                      float64
		Sessions                         int
		Level, Buildings, Ping           *int
		Banned                           bool
	}]
	if found, err := readJSON(filepath.Join(dir, "players.json"), &roster); err != nil {
		return rep, fmt.Errorf("players.json: %w", err)
	} else if found {
		n := 0
		for _, p := range roster {
			if p.PlayerID == "" {
				continue
			}
			id := p.PlayerID
			if !strings.HasPrefix(id, "user:") {
				id = players.Key(id)
			}
			rec := store.Player{PlayerID: id, UserID: p.UserID, Name: p.Name, Names: p.Names, PlayMinutes: p.PlayMinutes, Sessions: p.Sessions,
				Level: p.Level, Buildings: p.Buildings, Ping: p.Ping, IP: p.IP, Note: p.Note, Banned: p.Banned,
				FirstSeen: ptr(parseLocal("2006-01-02T15:04:05", p.FirstSeen))}
			// Records never seen live only had autosave timestamps as "last seen"
			if p.Sessions > 0 {
				rec.LastSeen = ptr(parseLocal("2006-01-02T15:04:05", p.LastSeen))
			}
			st.PutPlayer(ctx, rec)
			n++
		}
		rep.add("player history: %d records", n)
	}

	if f, err := os.Open(filepath.Join(dir, "player-events.log")); err == nil {
		n := 0
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			parts := strings.SplitN(strings.TrimPrefix(sc.Text(), "\uFEFF"), "|", 4)
			if len(parts) == 4 {
				st.AddPlayerEvent(ctx, store.PlayerEvent{At: parseLocal("2006-01-02 15:04:05", parts[0]), Kind: parts[1], Name: parts[2], PlayerID: parts[3]})
				n++
			}
		}
		f.Close()
		rep.add("activity log: %d events", n)
	}

	var sched maint.Config = maint.DefaultConfig()
	if found, err := readJSON(filepath.Join(dir, "schedule.json"), &sched); err != nil {
		return rep, fmt.Errorf("schedule.json: %w", err)
	} else if found {
		if err := sched.Validate(); err != nil {
			rep.add("schedule: skipped (%v)", err)
		} else {
			st.SetJSON(ctx, "maint.config", sched)
			rep.add("schedule: restart %s, backup %s (keep %d days), update check %s", sched.Restart.Time, sched.Backup.Time, sched.Backup.KeepDays, sched.Update.Time)
		}
		if sched.Backup.NASPath != "" {
			rep.add("NAS: path and user imported; re-enter the password on the Maintenance tab (the old panel's copy is locked to Windows' SYSTEM account)")
		}
	}

	var mods list[struct {
		ID, Name, File, Note string
		Types, Needs         list[string]
		Files                list[store.ModFile]
		Ignored              int
		Enabled, Removed     bool
		RemoveFiles          list[string]
		Added                string
	}]
	if found, err := readJSON(filepath.Join(dir, "manual-mods.json"), &mods); err != nil {
		return rep, fmt.Errorf("manual-mods.json: %w", err)
	} else if found {
		n := 0
		for _, m := range mods {
			if m.ID == "" || m.Removed {
				continue
			}
			src := filepath.Join(dir, "mod-store", m.ID)
			if err := copyTree(src, filepath.Join(modStore, m.ID)); err != nil {
				rep.add("mod %s: stored files missing (%v); skipped", m.Name, err)
				continue
			}
			st.PutManualMod(ctx, store.ManualMod{ID: m.ID, Name: m.Name, File: m.File, Types: m.Types, Needs: m.Needs, Files: m.Files,
				Ignored: m.Ignored, Enabled: m.Enabled, RemoveFiles: m.RemoveFiles, Note: m.Note, AddedAt: parseLocal("2006-01-02 15:04", m.Added)})
			n++
		}
		rep.add("manual mods: %d (with their stored files)", n)
	}
	if len(rep.Lines) == 0 {
		return rep, fmt.Errorf("no legacy panel files found in %s", dir)
	}
	return rep, nil
}

func copyTree(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	})
}
