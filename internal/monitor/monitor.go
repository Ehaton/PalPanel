// Package monitor runs PalPanel's background loop: player tracking and the allow list,
// the startup watchdog, and the maintenance schedule.
package monitor

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/maint"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/mods"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

// BootNote is shown on the dashboard after the watchdog acts.
type BootNote struct {
	At      int64  `json:"at"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

type bootState struct {
	OKPid        int       `json:"okPid"`
	HungPid      int       `json:"hungPid"`
	LastGoodMods []string  `json:"lastGoodMods"`
	HaveBaseline bool      `json:"haveBaseline"`
	Note         *BootNote `json:"note"`
}

const bootKey = "boot.state"

// Monitor ties the background services together.
type Monitor struct {
	Store       *store.Store
	Mgr         *server.Manager
	Players     *players.Service
	Mods        *mods.Manager
	Maint       *maint.Service
	Jobs        *jobs.Runner
	BootTimeout time.Duration
	Interval    time.Duration
}

// Run loops until ctx is canceled.
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.Interval)
	defer t.Stop()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Monitor) tick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("monitor: %v", r)
		}
	}()
	p, _ := m.Mgr.Ctrl.Process(ctx)
	switch {
	case p == nil:
		m.Players.MarkOffline(ctx)
	case m.Mgr.Ready(ctx):
		if list, err := m.Mgr.API.Players(ctx); err == nil {
			m.Players.Track(ctx, list)
		}
		m.recordGoodBoot(ctx, p.PID)
	default:
		m.watchBoot(ctx, p)
	}
	m.Maint.Tick(ctx)
}

func (m *Monitor) boot(ctx context.Context) bootState {
	var b bootState
	m.Store.GetJSON(ctx, bootKey, &b)
	return b
}

// Note returns the watchdog's message from the last 24 hours, if any.
func (m *Monitor) Note(ctx context.Context) *BootNote {
	b := m.boot(ctx)
	if b.Note != nil && time.Since(time.Unix(b.Note.At, 0)) < 24*time.Hour {
		return b.Note
	}
	return nil
}

// recordGoodBoot remembers which mods were on the first time each server process came up.
func (m *Monitor) recordGoodBoot(ctx context.Context, pid int) {
	b := m.boot(ctx)
	if b.OKPid == pid {
		return
	}
	ids, err := m.Mods.EnabledIDs(ctx)
	if err != nil {
		return
	}
	b.OKPid, b.LastGoodMods, b.HaveBaseline = pid, ids, true
	m.Store.SetJSON(ctx, bootKey, b)
}

// watchBoot rolls back mods enabled since the last good boot when a fresh server never
// opens its game port (a mod hung it while loading), then restarts it.
func (m *Monitor) watchBoot(ctx context.Context, p *server.Proc) {
	if p.StartedAt.IsZero() || time.Since(p.StartedAt) < m.BootTimeout || m.Jobs.Current() != nil {
		return
	}
	b := m.boot(ctx)
	if b.HungPid == p.PID {
		return
	}
	b.HungPid = p.PID
	note := func(msg string) {
		b.Note = &BootNote{At: time.Now().Unix(), Message: msg}
		m.Store.SetJSON(ctx, bootKey, b)
		m.Store.Audit(ctx, "watchdog", "startup hung", "server", msg, "")
		log.Print("watchdog: ", msg)
	}
	if !b.HaveBaseline {
		note(fmt.Sprintf("The server didn't finish starting within %d seconds. No known-good mod list yet, so nothing was rolled back.", int(m.BootTimeout.Seconds())))
		return
	}
	enabled, _ := m.Mods.EnabledIDs(ctx)
	good := map[string]bool{}
	for _, id := range b.LastGoodMods {
		good[id] = true
	}
	var suspects []string
	for _, id := range enabled {
		if !good[id] {
			suspects = append(suspects, id)
		}
	}
	if len(suspects) == 0 {
		note(fmt.Sprintf("The server didn't finish starting within %d seconds, and no mods changed since the last good start.", int(m.BootTimeout.Seconds())))
		return
	}
	at := time.Now().Format("2006-01-02 15:04")
	m.Mods.RollBack(ctx, suspects, "Turned off automatically on "+at+" because the server hung while starting with it")
	names := make([]string, 0, len(suspects))
	for _, id := range suspects {
		if mod, err := m.Store.GetManualMod(ctx, id); err == nil {
			names = append(names, mod.Name)
		}
	}
	note("The server hung while starting, so these newly enabled mods were turned off and the server restarted: " + strings.Join(names, ", "))
	m.Jobs.Start("recover", "watchdog", "Restarting after a hung start", func(ctx context.Context, progress func(string)) (string, error) {
		progress("Stopping the hung server")
		if err := m.Mgr.Ctrl.Kill(ctx); err != nil {
			return "", err
		}
		time.Sleep(3 * time.Second)
		progress("Starting without the rolled-back mods")
		if err := m.Mgr.Start(ctx); err != nil {
			return "", err
		}
		if !m.Mgr.WaitReady(ctx, m.BootTimeout) {
			return "", fmt.Errorf("the server still didn't start")
		}
		return "Server recovered", nil
	})
}
