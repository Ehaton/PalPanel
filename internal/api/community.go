package api

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/palworld"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
)

func day(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02") }

func isoPtr(unix *int64) *string {
	if unix == nil {
		return nil
	}
	s := time.Unix(*unix, 0).Format("2006-01-02T15:04:05")
	return &s
}

// onlinePlayer is a REST player plus the panel's allow-list and role state.
type onlinePlayer struct {
	palworld.Player
	Allowed   bool   `json:"allowed"`
	Role      string `json:"role"`
	LiveAdmin bool   `json:"liveAdmin"`
}

func (s *Server) decoratePlayers(r *http.Request, list []palworld.Player) ([]onlinePlayer, error) {
	allow, err := s.Store.ListAllow(r.Context())
	if err != nil {
		return nil, err
	}
	admins, err := s.Store.ListAdmins(r.Context())
	if err != nil {
		return nil, err
	}
	allowed, admin := map[string]bool{}, map[string]bool{}
	for _, a := range allow {
		allowed[a.UserID] = true
	}
	for _, a := range admins {
		admin[a.PlayerID] = true
	}
	_, live := s.Players.UE.RolesLive()
	out := make([]onlinePlayer, 0, len(list))
	for _, p := range list {
		key := players.Key(p.PlayerID)
		role := "player"
		if admin[key] {
			role = "admin"
		}
		out = append(out, onlinePlayer{Player: p, Allowed: allowed[p.UserID], Role: role, LiveAdmin: live[key] == "admin"})
	}
	return out, nil
}

// ---------- allow list ----------

func (s *Server) allowList(w http.ResponseWriter, r *http.Request, rq *req) error {
	list, err := s.Store.ListAllow(r.Context())
	if err != nil {
		return err
	}
	out := make([]map[string]string, 0, len(list))
	for _, a := range list {
		out = append(out, map[string]string{"userId": a.UserID, "name": a.Name, "added": day(a.AddedAt)})
	}
	return ok(w, map[string]any{"enforce": s.Players.Enforced(r.Context()), "players": out, "blocked": s.Players.RecentlyBlocked()})
}

func (s *Server) allowAdd(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ UserID, Name string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Players.Approve(r.Context(), b.UserID, strings.TrimSpace(b.Name)); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "approve", b.UserID, b.Name)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) allowRemove(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ UserID string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Store.RemoveAllow(r.Context(), b.UserID); err != nil {
		return err
	}
	s.audit(r, rq, "revoke approval", b.UserID, "")
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) allowEnforce(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Enabled bool }
	if err := decode(r, &b); err != nil {
		return err
	}
	if err := s.Players.SetEnforced(r.Context(), b.Enabled); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "allow list enforcement", "server", map[bool]string{true: "on", false: "off"}[b.Enabled])
	return ok(w, map[string]bool{"ok": true})
}

// ---------- roles ----------

func (s *Server) rolesInfo(w http.ResponseWriter, r *http.Request, rq *req) error {
	admins, err := s.Store.ListAdmins(r.Context())
	if err != nil {
		return err
	}
	out := make([]map[string]string, 0, len(admins))
	for _, a := range admins {
		out = append(out, map[string]string{"name": a.Name, "playerId": a.PlayerID, "userId": a.UserID, "added": day(a.AddedAt)})
	}
	active, _ := s.Players.UE.RolesLive()
	p, _ := s.Mgr.Ctrl.Process(r.Context())
	return ok(w, map[string]any{"admins": out, "scriptActive": active && p != nil, "ue4ss": s.Players.UE.Installed(), "installed": s.Players.UE.RolesInstalled()})
}

func (s *Server) rolesSet(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ PlayerID, UserID, Name, Role string }
	if err := decode(r, &b); err != nil {
		return err
	}
	fresh, err := s.Players.SetRole(r.Context(), b.PlayerID, b.UserID, b.Name, b.Role)
	if err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	s.audit(r, rq, "in-game role", b.Name+" "+players.Key(b.PlayerID), b.Role)
	p, _ := s.Mgr.Ctrl.Process(r.Context())
	msg := "Saved. Applies in game within 5 seconds."
	switch {
	case !s.Players.UE.Installed():
		msg = "Saved, but UE4SS is not installed, so roles can't be applied in game."
	case fresh && p != nil:
		msg = "Saved. Restart the server once to load the roles script; after that, changes apply within 5 seconds."
	}
	return ok(w, map[string]string{"message": msg})
}

// ---------- history ----------

type rosterView struct {
	PlayerID    string   `json:"playerId"`
	UserID      string   `json:"userId"`
	Name        string   `json:"name"`
	Names       []string `json:"names"`
	Online      bool     `json:"online"`
	FirstSeen   *string  `json:"firstSeen"`
	LastSeen    *string  `json:"lastSeen"`
	PlayMinutes int      `json:"playMinutes"`
	Sessions    int      `json:"sessions"`
	Level       *int     `json:"level"`
	Buildings   *int     `json:"buildings"`
	Ping        *int     `json:"ping"`
	IP          string   `json:"ip"`
	Note        string   `json:"note"`
	Allowed     bool     `json:"allowed"`
	Role        string   `json:"role"`
	Banned      bool     `json:"banned"`
}

// bannedUserIDs reads the server's ban list file, which the REST API's ban writes.
func (s *Server) bannedUserIDs() map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(s.Mgr.Cfg.PalDir, "Pal", "Saved", "SaveGames", "banlist.txt"))
	if err != nil {
		return out
	}
	for _, l := range strings.Split(string(data), "\n") {
		if id := strings.TrimSpace(l); id != "" {
			out[id] = true
		}
	}
	return out
}

func (s *Server) roster(w http.ResponseWriter, r *http.Request, rq *req) error {
	list, err := s.Store.ListPlayers(r.Context())
	if err != nil {
		return err
	}
	allow, _ := s.Store.ListAllow(r.Context())
	admins, _ := s.Store.ListAdmins(r.Context())
	allowed, admin := map[string]bool{}, map[string]bool{}
	for _, a := range allow {
		allowed[a.UserID] = true
	}
	for _, a := range admins {
		admin[a.PlayerID] = true
	}
	banned := s.bannedUserIDs()
	views := make([]rosterView, 0, len(list))
	for _, p := range list {
		role := "player"
		if admin[p.PlayerID] {
			role = "admin"
		}
		views = append(views, rosterView{
			PlayerID: p.PlayerID, UserID: p.UserID, Name: p.Name, Names: p.Names, Online: s.Players.IsOnline(p.PlayerID),
			FirstSeen: isoPtr(p.FirstSeen), LastSeen: isoPtr(p.LastSeen), PlayMinutes: int(p.PlayMinutes + 0.5), Sessions: p.Sessions,
			Level: p.Level, Buildings: p.Buildings, Ping: p.Ping, IP: p.IP, Note: p.Note,
			Allowed: allowed[p.UserID], Role: role, Banned: p.Banned || banned[p.UserID],
		})
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	events, err := s.Store.ListPlayerEvents(r.Context(), 60)
	if err != nil {
		return err
	}
	ev := make([]map[string]string, 0, len(events))
	for _, e := range events {
		ev = append(ev, map[string]string{"at": time.Unix(e.At, 0).Format("2006-01-02 15:04:05"), "kind": e.Kind, "name": e.Name, "playerId": e.PlayerID})
	}
	return ok(w, map[string]any{"players": views, "events": ev})
}

func (s *Server) rosterNote(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ PlayerID, Note string }
	if err := decode(r, &b); err != nil {
		return err
	}
	p, err := s.Store.GetPlayer(r.Context(), b.PlayerID)
	if err != nil {
		return errStatus(http.StatusNotFound, "Unknown player")
	}
	if len(b.Note) > 1000 {
		b.Note = b.Note[:1000]
	}
	p.Note = b.Note
	if err := s.Store.PutPlayer(r.Context(), p); err != nil {
		return err
	}
	s.audit(r, rq, "player note", p.Name, b.Note)
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) rosterForget(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ PlayerID string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if s.Players.IsOnline(b.PlayerID) {
		return errStatus(http.StatusBadRequest, "That player is online right now")
	}
	p, _ := s.Store.GetPlayer(r.Context(), b.PlayerID)
	if err := s.Store.DeletePlayer(r.Context(), b.PlayerID); err != nil {
		return err
	}
	s.audit(r, rq, "forget player", p.Name+" "+b.PlayerID, "history record only")
	return ok(w, map[string]bool{"ok": true})
}
