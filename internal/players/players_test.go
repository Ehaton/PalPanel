package players

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/palworld"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

const bean = "EC30E6A5000000000000000000000000"

func newSvc(t *testing.T) (*Service, *store.Store) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, ue4ss.For(t.TempDir()), nil), st
}

func TestKey(t *testing.T) {
	if Key("ec30e6a5-0000-0000-0000-000000000000") != bean {
		t.Fatal("Key should uppercase and strip dashes")
	}
}

func TestTrackSessionsAndPlaytime(t *testing.T) {
	s, st := newSvc(t)
	ctx := context.Background()
	st.AddAllow(ctx, "steam_1", "WiseOldBean", 0)
	s.Seed(ctx)
	if _, err := st.GetPlayer(ctx, "user:steam_1"); err != nil {
		t.Fatal("approved player should be seeded as a placeholder")
	}
	online := []palworld.Player{{Name: "WiseOldBean", PlayerID: bean, UserID: "steam_1", Level: 12, Ping: 20}}
	s.Track(ctx, online)
	// Pretend 30 seconds passed between checks
	s.mu.Lock()
	s.lastTrack = s.lastTrack.Add(-30 * time.Second)
	s.mu.Unlock()
	s.Track(ctx, online)
	p, err := st.GetPlayer(ctx, bean)
	if err != nil {
		t.Fatal(err)
	}
	if p.Sessions != 1 || p.PlayMinutes < 0.49 || p.PlayMinutes > 0.6 || *p.Level != 12 || p.FirstSeen == nil {
		t.Fatalf("record = %+v", p)
	}
	if _, err := st.GetPlayer(ctx, "user:steam_1"); err == nil {
		t.Fatal("placeholder should merge into the real record on join")
	}
	s.Track(ctx, nil)
	s.Track(ctx, online)
	events, _ := st.ListPlayerEvents(ctx, 10)
	if len(events) != 3 || events[1].Kind != "left" {
		t.Fatalf("events = %+v", events)
	}
	if p, _ = st.GetPlayer(ctx, bean); p.Sessions != 2 {
		t.Fatalf("sessions = %d, want 2", p.Sessions)
	}
	s.MarkOffline(ctx)
	if events, _ = st.ListPlayerEvents(ctx, 1); events[0].Kind != "left (server stopped)" {
		t.Fatalf("last event = %+v", events[0])
	}
}

func TestAllowEnforcementNeedsSomeone(t *testing.T) {
	s, _ := newSvc(t)
	ctx := context.Background()
	if err := s.SetEnforced(ctx, true); err == nil {
		t.Fatal("enforcing an empty allow list should be refused")
	}
	s.Approve(ctx, "steam_1", "Bean")
	if err := s.SetEnforced(ctx, true); err != nil || !s.Enforced(ctx) {
		t.Fatalf("enforce: %v", err)
	}
}

func TestSetRoleValidates(t *testing.T) {
	s, st := newSvc(t)
	ctx := context.Background()
	if _, err := s.SetRole(ctx, "not-an-id", "", "", "admin"); err == nil {
		t.Fatal("bad player id accepted")
	}
	if _, err := s.SetRole(ctx, bean, "steam_1", "Bean", "admin"); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAdmins(ctx); len(list) != 1 {
		t.Fatal("admin not stored")
	}
	s.SetRole(ctx, bean, "steam_1", "Bean", "player")
	if list, _ := st.ListAdmins(ctx); len(list) != 0 {
		t.Fatal("admin not removed")
	}
}
