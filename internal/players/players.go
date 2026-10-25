// Package players tracks who plays (history, joins/leaves), enforces the allow list,
// and manages in-game admin roles.
package players

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/palworld"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

// KickMessage is shown to players removed by the allow list.
const KickMessage = "This server is invite-only. Ask the host to approve you, then rejoin."

const enforceKey = "allowlist.enforce"

var hexID = regexp.MustCompile(`^[0-9A-F]{32}$`)

// Key normalizes a player ID to 32 uppercase hex characters.
func Key(id string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(id) {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'F') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Blocked is a player recently kicked by the allow list.
type Blocked struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	At     string `json:"at"`
}

// Service holds player state for one server.
type Service struct {
	Store *store.Store
	UE    ue4ss.Paths
	API   *palworld.Client

	mu        sync.Mutex
	online    map[string]bool
	lastTrack time.Time
	blocked   map[string]Blocked
}

// New returns a service.
func New(st *store.Store, ue ue4ss.Paths, api *palworld.Client) *Service {
	return &Service{Store: st, UE: ue, API: api, online: map[string]bool{}, blocked: map[string]Blocked{}}
}

// IsOnline reports whether a player ID was online at the last check.
func (s *Service) IsOnline(playerID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.online[playerID]
}

// ---------- allow list ----------

// Enforced reports whether unapproved players are kicked.
func (s *Service) Enforced(ctx context.Context) bool {
	var on bool
	s.Store.GetJSON(ctx, enforceKey, &on)
	return on
}

// SetEnforced turns enforcement on or off; turning it on needs at least one approved player.
func (s *Service) SetEnforced(ctx context.Context, on bool) error {
	if on {
		list, err := s.Store.ListAllow(ctx)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return fmt.Errorf("approve at least yourself before turning the allow list on")
		}
	}
	return s.Store.SetJSON(ctx, enforceKey, on)
}

// Approve adds a player and clears them from the blocked list.
func (s *Service) Approve(ctx context.Context, userID, name string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("a user ID is required")
	}
	if err := s.Store.AddAllow(ctx, userID, name, 0); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.blocked, userID)
	s.mu.Unlock()
	return nil
}

// RecentlyBlocked returns kicked players, newest first.
func (s *Service) RecentlyBlocked() []Blocked {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Blocked, 0, len(s.blocked))
	for _, b := range s.blocked {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
}

// enforceAllow kicks online players who aren't approved.
func (s *Service) enforceAllow(ctx context.Context, online []palworld.Player) {
	if !s.Enforced(ctx) {
		return
	}
	list, err := s.Store.ListAllow(ctx)
	if err != nil {
		return
	}
	ok := map[string]bool{}
	for _, a := range list {
		ok[a.UserID] = true
	}
	for _, p := range online {
		// Players still loading in can appear without an ID; catch them on the next pass
		if p.UserID == "" || ok[p.UserID] {
			continue
		}
		if err := s.API.Kick(ctx, p.UserID, KickMessage); err != nil {
			log.Printf("allow list kick %s: %v", p.UserID, err)
			continue
		}
		s.mu.Lock()
		s.blocked[p.UserID] = Blocked{UserID: p.UserID, Name: p.Name, At: time.Now().Format("2006-01-02 15:04")}
		s.mu.Unlock()
		s.Store.Audit(ctx, "allow list", "kick", p.UserID, p.Name, "")
	}
}

// ---------- history ----------

// Track updates history from the current player list (call every few seconds while the
// server is up) and enforces the allow list. Call MarkOffline when the server is down.
func (s *Service) Track(ctx context.Context, online []palworld.Player) {
	now := time.Now()
	s.mu.Lock()
	// Only count playtime across consecutive checks, not across downtime
	elapsed := 0.0
	if !s.lastTrack.IsZero() {
		if d := now.Sub(s.lastTrack); d < time.Minute {
			elapsed = d.Minutes()
		}
	}
	s.lastTrack = now
	prev := s.online
	s.mu.Unlock()

	seen := map[string]bool{}
	for _, p := range online {
		key := Key(p.PlayerID)
		if !hexID.MatchString(key) {
			continue
		}
		seen[key] = true
		rec, err := s.Store.GetPlayer(ctx, key)
		if err != nil {
			rec = store.Player{PlayerID: key}
		}
		// A placeholder seeded from the allow list (keyed by user ID) is the same person
		if seed, err := s.Store.GetPlayer(ctx, "user:"+p.UserID); err == nil {
			if rec.Note == "" {
				rec.Note = seed.Note
			}
			s.Store.DeletePlayer(ctx, seed.PlayerID)
		}
		ts := now.Unix()
		if rec.FirstSeen == nil {
			rec.FirstSeen = &ts
		}
		if !prev[key] {
			rec.Sessions++
			s.Store.AddPlayerEvent(ctx, store.PlayerEvent{Kind: "joined", Name: p.Name, PlayerID: key})
		} else {
			rec.PlayMinutes += elapsed
		}
		if p.Name != "" {
			rec.Name = p.Name
			if !contains(rec.Names, p.Name) {
				rec.Names = append(rec.Names, p.Name)
			}
		}
		lvl, bld, ping := p.Level, p.BuildingCount, int(p.Ping)
		rec.UserID, rec.LastSeen, rec.Level, rec.Buildings, rec.Ping, rec.IP = p.UserID, &ts, &lvl, &bld, &ping, p.IP
		if err := s.Store.PutPlayer(ctx, rec); err != nil {
			log.Printf("player history: %v", err)
		}
	}
	for key := range prev {
		if !seen[key] {
			if rec, err := s.Store.GetPlayer(ctx, key); err == nil {
				s.Store.AddPlayerEvent(ctx, store.PlayerEvent{Kind: "left", Name: rec.Name, PlayerID: key})
			}
		}
	}
	s.mu.Lock()
	s.online = seen
	s.mu.Unlock()
	s.enforceAllow(ctx, online)
}

// MarkOffline records everyone as having left because the server went down.
func (s *Service) MarkOffline(ctx context.Context) {
	s.mu.Lock()
	prev := s.online
	s.online, s.lastTrack = map[string]bool{}, time.Time{}
	s.mu.Unlock()
	for key := range prev {
		if rec, err := s.Store.GetPlayer(ctx, key); err == nil {
			s.Store.AddPlayerEvent(ctx, store.PlayerEvent{Kind: "left (server stopped)", Name: rec.Name, PlayerID: key})
		}
	}
}

// Seed makes sure approved players, admins, and existing saves have history records,
// so friends appear before their next visit.
func (s *Service) Seed(ctx context.Context) error {
	players, err := s.Store.ListPlayers(ctx)
	if err != nil {
		return err
	}
	byUser := map[string]bool{}
	byID := map[string]bool{}
	for _, p := range players {
		byID[p.PlayerID] = true
		if p.UserID != "" {
			byUser[p.UserID] = true
		}
	}
	admins, _ := s.Store.ListAdmins(ctx)
	for _, a := range admins {
		if !byID[a.PlayerID] {
			s.Store.PutPlayer(ctx, store.Player{PlayerID: a.PlayerID, UserID: a.UserID, Name: a.Name, Names: []string{a.Name}})
			byID[a.PlayerID], byUser[a.UserID] = true, true
		}
	}
	allow, _ := s.Store.ListAllow(ctx)
	for _, a := range allow {
		if !byUser[a.UserID] {
			s.Store.PutPlayer(ctx, store.Player{PlayerID: "user:" + a.UserID, UserID: a.UserID, Name: a.Name, Names: []string{a.Name}})
			byUser[a.UserID] = true
		}
	}
	// Save creation time is a fair "first seen"; write times are useless (autosaves touch every file)
	worlds, _ := filepath.Glob(filepath.Join(s.UE.PalDir, "Pal", "Saved", "SaveGames", "0", "*", "Players", "*.sav"))
	for _, f := range worlds {
		key := Key(strings.TrimSuffix(filepath.Base(f), ".sav"))
		if !hexID.MatchString(key) || strings.Contains(filepath.Base(f), "_") {
			continue
		}
		rec, err := s.Store.GetPlayer(ctx, key)
		if err != nil {
			rec = store.Player{PlayerID: key, Name: "Unknown (from save file)", Names: []string{}}
		}
		if rec.FirstSeen == nil {
			if st, err := os.Stat(f); err == nil {
				ts := creationTime(st).Unix()
				rec.FirstSeen = &ts
			}
		}
		s.Store.PutPlayer(ctx, rec)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ---------- roles ----------

// SetRole marks a player Admin or Player and refreshes the roles script. fresh reports
// that the script was (re)written and needs one restart to load.
func (s *Service) SetRole(ctx context.Context, playerID, userID, name, role string) (fresh bool, err error) {
	key := Key(playerID)
	if !hexID.MatchString(key) {
		return false, fmt.Errorf("a player ID (32 hex characters) is required")
	}
	if role != "admin" && role != "player" {
		return false, fmt.Errorf("unknown role %q", role)
	}
	if err := s.Store.SetAdmin(ctx, store.Admin{PlayerID: key, UserID: userID, Name: name}, role == "admin"); err != nil {
		return false, err
	}
	return s.SyncRoles(ctx)
}

// SyncRoles writes the roles script and current admin list.
func (s *Service) SyncRoles(ctx context.Context) (fresh bool, err error) {
	admins, err := s.Store.ListAdmins(ctx)
	if err != nil {
		return false, err
	}
	ids := make([]string, 0, len(admins))
	for _, a := range admins {
		ids = append(ids, a.PlayerID)
	}
	return s.UE.InstallRoles(ids)
}
