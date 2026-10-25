package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/monitor"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/settings"
)

// bootTimeout is how long a start may take before the server counts as stuck.
const bootTimeout = 180

func (s *Server) status(w http.ResponseWriter, r *http.Request, rq *req) error {
	st := s.Mgr.Status(r.Context())
	return ok(w, struct {
		server.Status
		Job         *jobs.Active      `json:"job"`
		BootTimeout int               `json:"bootTimeout"`
		BootNote    *monitor.BootNote `json:"bootNote"`
	}{st, s.Jobs.Current(), bootTimeout, s.Monitor.Note(r.Context())})
}

func (s *Server) players(w http.ResponseWriter, r *http.Request, rq *req) error {
	if p, _ := s.Mgr.Ctrl.Process(r.Context()); p == nil {
		return ok(w, map[string]any{"players": []any{}, "error": "Server is not running"})
	}
	if !s.Mgr.Ready(r.Context()) {
		return ok(w, map[string]any{"players": []any{}, "error": "Server is still starting"})
	}
	list, err := s.Mgr.API.Players(r.Context())
	if err != nil {
		return err
	}
	decorated, err := s.decoratePlayers(r, list)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"players": decorated})
}

func (s *Server) announce(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Message string }
	if err := decode(r, &b); err != nil {
		return err
	}
	b.Message = strings.TrimSpace(b.Message)
	if b.Message == "" || len(b.Message) > 500 {
		return errStatus(http.StatusBadRequest, "Message must be 1-500 characters")
	}
	if err := s.Mgr.API.Announce(r.Context(), b.Message); err != nil {
		return err
	}
	s.audit(r, rq, "announce", "server", b.Message)
	return ok(w, map[string]bool{"ok": true})
}

type playerAction struct {
	UserID  string `json:"userid"`
	Message string `json:"message"`
}

func (s *Server) playerAction(r *http.Request) (playerAction, error) {
	var b playerAction
	if err := decode(r, &b); err != nil {
		return b, err
	}
	if b.UserID = strings.TrimSpace(b.UserID); b.UserID == "" {
		return b, errStatus(http.StatusBadRequest, "A user ID is required")
	}
	return b, nil
}

func (s *Server) kick(w http.ResponseWriter, r *http.Request, rq *req) error {
	b, err := s.playerAction(r)
	if err != nil {
		return err
	}
	if err := s.Mgr.API.Kick(r.Context(), b.UserID, b.Message); err != nil {
		return err
	}
	s.audit(r, rq, "kick", b.UserID, b.Message)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) ban(w http.ResponseWriter, r *http.Request, rq *req) error {
	b, err := s.playerAction(r)
	if err != nil {
		return err
	}
	if err := s.Mgr.API.Ban(r.Context(), b.UserID, b.Message); err != nil {
		return err
	}
	s.Store.SetBannedByUser(r.Context(), b.UserID, true)
	s.audit(r, rq, "ban", b.UserID, b.Message)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) unban(w http.ResponseWriter, r *http.Request, rq *req) error {
	b, err := s.playerAction(r)
	if err != nil {
		return err
	}
	if err := s.Mgr.API.Unban(r.Context(), b.UserID); err != nil {
		return err
	}
	s.Store.SetBannedByUser(r.Context(), b.UserID, false)
	s.audit(r, rq, "unban", b.UserID, "")
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) save(w http.ResponseWriter, r *http.Request, rq *req) error {
	if err := s.Mgr.API.Save(r.Context()); err != nil {
		return err
	}
	s.audit(r, rq, "save world", "server", "")
	return ok(w, map[string]bool{"ok": true})
}

// startJob runs fn in the background and answers right away.
func (s *Server) startJob(w http.ResponseWriter, rq *req, kind, first, reply string, fn jobs.Func) error {
	id, err := s.Jobs.Start(kind, rq.user.Username, first, fn)
	if errors.Is(err, jobs.ErrBusy) {
		if cur := s.Jobs.Current(); cur != nil {
			return errStatus(http.StatusConflict, fmt.Sprintf("Busy: %s (%s)", cur.Kind, cur.Message))
		}
		return errStatus(http.StatusConflict, err.Error())
	}
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"jobId": id, "message": reply})
}

func (s *Server) startAndWait(ctx context.Context, progress func(string)) (string, error) {
	progress("Starting the server")
	if err := s.Mgr.Start(ctx); err != nil {
		return "", err
	}
	progress("Waiting for the server to open its game port")
	if !s.Mgr.WaitReady(ctx, bootTimeout*time.Second) {
		return "", fmt.Errorf("the server didn't open its game port within %d seconds", bootTimeout)
	}
	return "Server is up", nil
}

func (s *Server) serverAction(w http.ResponseWriter, r *http.Request, rq *req) error {
	action := r.PathValue("action")
	s.audit(r, rq, "server "+action, "server", "")
	switch action {
	case "start":
		return s.startJob(w, rq, "start", "Starting the server", "Starting. It takes about 30 seconds.", s.startAndWait)
	case "stop":
		return s.startJob(w, rq, "stop", "Stopping the server", "Stopping. Players get a 5-second warning.",
			func(ctx context.Context, progress func(string)) (string, error) {
				return "Server stopped", s.Mgr.Stop(ctx, "Server stopping in 5 seconds", progress)
			})
	case "restart":
		return s.startJob(w, rq, "restart", "Restarting the server", "Restarting. It takes about a minute.",
			func(ctx context.Context, progress func(string)) (string, error) {
				if err := s.Mgr.Stop(ctx, "Server restarting in 5 seconds", progress); err != nil {
					return "", err
				}
				return s.startAndWait(ctx, progress)
			})
	}
	return errStatus(http.StatusNotFound, "Unknown action "+action)
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, rq *req) error {
	data, err := os.ReadFile(s.Mgr.Cfg.SettingsPath())
	if err != nil {
		return err
	}
	opts, err := settings.Parse(string(data))
	if err != nil {
		return errStatus(http.StatusConflict, err.Error()+". Start the server once so it creates the file.")
	}
	return ok(w, map[string]any{"settings": opts})
}

// saveSettings validates first, then stops the server (it rewrites its ini on exit),
// writes the file with a .bak copy, and starts it again if it was running.
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct {
		Items []settings.Option `json:"items"`
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	path := s.Mgr.Cfg.SettingsPath()
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := settings.Render(string(current), b.Items); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	changed := diffSettings(string(current), b.Items)
	s.audit(r, rq, "settings saved", "PalWorldSettings.ini", strings.Join(changed, ", "))
	return s.startJob(w, rq, "settings", "Saving settings", "Saving. A running server restarts to apply them.",
		func(ctx context.Context, progress func(string)) (string, error) {
			p, _ := s.Mgr.Ctrl.Process(ctx)
			wasRunning := p != nil
			if wasRunning {
				if err := s.Mgr.Stop(ctx, "Server restarting in 5 seconds to apply new settings", progress); err != nil {
					return "", err
				}
			}
			progress("Writing PalWorldSettings.ini")
			fresh, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			out, err := settings.Render(string(fresh), b.Items)
			if err != nil {
				return "", err
			}
			if err := os.WriteFile(path+".bak", fresh, 0o644); err != nil {
				return "", err
			}
			if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
				return "", err
			}
			if !wasRunning {
				return "Saved. Settings apply when the server starts.", nil
			}
			if _, err := s.startAndWait(ctx, progress); err != nil {
				return "", err
			}
			return "Saved and restarted with the new settings", nil
		})
}

// diffSettings lists the keys that changed, hiding password values.
func diffSettings(ini string, items []settings.Option) []string {
	old, _ := settings.Parse(ini)
	prev := map[string]string{}
	for _, o := range old {
		prev[o.Key] = fmt.Sprint(o.Value)
	}
	var out []string
	for _, o := range items {
		v := fmt.Sprint(o.Value)
		if prev[o.Key] == v {
			continue
		}
		if strings.Contains(strings.ToLower(o.Key), "password") {
			out = append(out, o.Key+" changed")
		} else {
			out = append(out, fmt.Sprintf("%s: %s → %s", o.Key, prev[o.Key], v))
		}
	}
	if len(out) == 0 {
		out = []string{"no changes"}
	}
	return out
}

func (s *Server) jobList(w http.ResponseWriter, r *http.Request, rq *req) error {
	recent, err := s.Store.ListJobs(r.Context(), 20)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"active": s.Jobs.Current(), "recent": recent})
}
