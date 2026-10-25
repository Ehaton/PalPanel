package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/mods"
)

// applyIfStopped copies mod changes in right away when the server is down; otherwise
// they wait for the next start.
func (s *Server) applyIfStopped(r *http.Request) string {
	if p, _ := s.Mgr.Ctrl.Process(r.Context()); p != nil {
		return "Saved. Restart to apply."
	}
	if err := s.Mods.Apply(r.Context()); err != nil {
		return "Saved, but applying failed: " + err.Error()
	}
	return "Applied."
}

func (s *Server) modsInfo(w http.ResponseWriter, r *http.Request, rq *req) error {
	manual, err := s.Mods.Views(r.Context())
	if err != nil {
		return err
	}
	p, _ := s.Mgr.Ctrl.Process(r.Context())
	return ok(w, map[string]any{
		"globalEnabled": s.Mods.GlobalEnabled(), "mods": s.Mods.Packages(),
		"workshopRoot": s.Mods.WorkshopRoot(), "defaultRoot": s.Mods.DefaultWorkshopRoot(),
		"manual": manual, "ue4ss": s.Mods.UE.Installed(), "palschema": s.Mods.UE.PalSchemaInstalled(), "serverRunning": p != nil,
	})
}

func (s *Server) modsUpload(w http.ResponseWriter, r *http.Request, rq *req) error {
	// Big archives over a slow link need longer than the server-wide timeouts
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(30 * time.Minute))
	rc.SetWriteDeadline(time.Now().Add(31 * time.Minute))
	name, _ := url.PathUnescape(r.Header.Get("X-Filename"))
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	if name == "" || name == "." {
		name = "upload.zip"
	}
	dir, err := mods.Upload(http.MaxBytesReader(w, r.Body, 2<<30), name)
	if err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	defer os.RemoveAll(dir)
	extracted := filepath.Join(dir, "x")
	if info := mods.FindInfoJSON(extracted); info != "" {
		p, err := s.Mods.InstallPackage(info)
		if err != nil {
			return errStatus(http.StatusBadRequest, err.Error())
		}
		s.audit(r, rq, "mod uploaded", p.PackageName, "Workshop package "+p.Version)
		msg := fmt.Sprintf("Installed %s %s. Enable it, then restart.", p.Name, p.Version)
		if !p.IsServer {
			msg += " Warning: Info.json does not mark it IsServer, so it may not run on a dedicated server."
		}
		return ok(w, map[string]any{"message": msg, "warn": !p.IsServer})
	}
	m, err := s.Mods.InstallManual(r.Context(), extracted, name)
	if err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "mod uploaded", m.Name, strings.Join(m.Types, ", "))
	msg := fmt.Sprintf("Added %s (%s). Turn it on, then restart.", m.Name, strings.Join(m.Types, ", "))
	var missing []string
	for _, n := range m.Needs {
		if (n == "UE4SS" && !s.Mods.UE.Installed()) || (n == "PalSchema" && !s.Mods.UE.PalSchemaInstalled()) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		msg += " Needs " + strings.Join(missing, " and ") + " installed first."
	}
	if p, _ := s.Mgr.Ctrl.Process(r.Context()); p == nil {
		s.Mods.Apply(r.Context())
	}
	return ok(w, map[string]any{"message": msg, "warn": len(missing) > 0})
}

func (s *Server) modsToggle(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct {
		PackageName string
		Enabled     bool
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Mods.SetPackageEnabled(b.PackageName, b.Enabled); err != nil {
		return err
	}
	s.audit(r, rq, "mod toggled", b.PackageName, fmt.Sprintf("enabled=%v", b.Enabled))
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) modsGlobal(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Enabled bool }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Mods.SetModIni(b.Enabled, s.Mods.ActivePackages()); err != nil {
		return err
	}
	s.audit(r, rq, "mods global switch", "PalModSettings.ini", fmt.Sprintf("enabled=%v", b.Enabled))
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) modsDelete(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ PackageName string }
	if err := decode(r, &b); err != nil {
		return err
	}
	msg, err := s.Mods.DeletePackage(b.PackageName)
	if err != nil {
		return err
	}
	s.audit(r, rq, "mod removed", b.PackageName, msg)
	return ok(w, map[string]string{"message": msg})
}

func (s *Server) modsRoot(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Path string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Mods.SetWorkshopRoot(strings.TrimSpace(b.Path)); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "workshop folder", "PalModSettings.ini", b.Path)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) manualToggle(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct {
		ID      string
		Enabled bool
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Mods.SetEnabled(r.Context(), b.ID, b.Enabled); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "mod toggled", b.ID, fmt.Sprintf("enabled=%v", b.Enabled))
	return ok(w, map[string]string{"message": s.applyIfStopped(r)})
}

func (s *Server) manualRemove(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ ID string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Mods.MarkRemoved(r.Context(), b.ID); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "mod removed", b.ID, "")
	msg := s.applyIfStopped(r)
	if msg == "Saved. Restart to apply." {
		msg = "Will be removed at the next restart."
	}
	return ok(w, map[string]string{"message": msg})
}

// ---------- maintenance ----------

func (s *Server) scheduleInfo(w http.ResponseWriter, r *http.Request, rq *req) error {
	results, update := s.Maint.Results(r.Context())
	var running *jobs.Active
	if cur := s.Jobs.Current(); cur != nil {
		running = cur
	}
	zone, _ := time.Now().Zone()
	return ok(w, map[string]any{
		"config": s.Maint.Config(r.Context()), "results": results, "update": update, "running": running,
		"nasHasPassword": s.Maint.HasNASPassword(r.Context()), "backups": s.Maint.Backups(), "backupDir": s.Maint.BackupDir,
		"serverTime": time.Now().Format("2006-01-02 15:04"), "timeZone": zone,
	})
}

func (s *Server) scheduleSave(w http.ResponseWriter, r *http.Request, rq *req) error {
	c := s.Maint.Config(r.Context())
	if err := decode(r, &c); err != nil {
		return err
	}
	if err := s.Maint.SaveConfig(r.Context(), c); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "schedule saved", "maintenance", fmt.Sprintf("restart %v@%s, backup %v@%s keep %dd, update %v@%s auto=%v",
		c.Restart.Enabled, c.Restart.Time, c.Backup.Enabled, c.Backup.Time, c.Backup.KeepDays, c.Update.Enabled, c.Update.Time, c.Update.AutoApply))
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) nasSave(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Path, User, Password string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Maint.SetNAS(r.Context(), b.Path, b.User, b.Password); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	detail := b.Path + " as " + b.User
	if b.Password != "" {
		detail += " (password changed)"
	}
	s.audit(r, rq, "NAS settings", "backups", detail)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) nasTest(w http.ResponseWriter, r *http.Request, rq *req) error {
	msg, err := s.Maint.TestNAS(r.Context())
	if err != nil {
		return errStatus(http.StatusBadGateway, err.Error())
	}
	return ok(w, map[string]string{"message": msg})
}

func (s *Server) jobRun(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Job string }
	if err := decode(r, &b); err != nil {
		return err
	}
	id, err := s.Maint.Run(b.Job, rq.user.Username)
	if errors.Is(err, jobs.ErrBusy) {
		return errStatus(http.StatusConflict, "Another job is already running")
	}
	if err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "run job", b.Job, "")
	return ok(w, map[string]any{"ok": true, "jobId": id})
}
