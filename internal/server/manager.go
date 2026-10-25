package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/palworld"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/settings"
)

// Manager combines process control with the REST API.
type Manager struct {
	Cfg  config.Server
	Ctrl Controller
	API  *palworld.Client
	// BeforeStart runs just before each launch, while the server is stopped
	// (installing mod files that Windows would otherwise lock, refreshing scripts).
	BeforeStart func(ctx context.Context)
}

// NewManager builds a manager for cfg.
func NewManager(cfg config.Server) (*Manager, error) {
	ctrl, err := NewController(cfg)
	if err != nil {
		return nil, err
	}
	m := &Manager{Cfg: cfg, Ctrl: ctrl}
	m.API = palworld.New(cfg.RESTURL, m.AdminPassword)
	return m, nil
}

// AdminPassword returns the configured override or the value in PalWorldSettings.ini.
func (m *Manager) AdminPassword() (string, error) {
	if m.Cfg.AdminPassword != "" {
		return m.Cfg.AdminPassword, nil
	}
	data, err := os.ReadFile(m.Cfg.SettingsPath())
	if err != nil {
		return "", err
	}
	pw, ok := settings.Get(string(data), "AdminPassword")
	if !ok || pw == "" {
		return "", errors.New("AdminPassword is not set in PalWorldSettings.ini")
	}
	return pw, nil
}

// Ready reports whether the game is accepting players: its UDP port is open,
// or, where ports can't be inspected, the REST API answers.
func (m *Manager) Ready(ctx context.Context) bool {
	if listening, supported := udpListening(m.Cfg.GamePort); supported {
		return listening
	}
	_, err := m.API.Info(ctx)
	return err == nil
}

// Status is everything the dashboard shows about the server.
type Status struct {
	Running    bool              `json:"running"`
	Ready      bool              `json:"ready"`
	PID        int               `json:"pid,omitempty"`
	StartedSec int64             `json:"startedSec,omitempty"`
	Uptime     string            `json:"uptime,omitempty"`
	MemMB      int               `json:"memMB,omitempty"`
	Info       *palworld.Info    `json:"info,omitempty"`
	Metrics    *palworld.Metrics `json:"metrics,omitempty"`
	APIError   string            `json:"apiError,omitempty"`
}

// Status inspects the process and, when ready, queries the REST API.
func (m *Manager) Status(ctx context.Context) Status {
	var s Status
	p, err := m.Ctrl.Process(ctx)
	if err != nil {
		s.APIError = err.Error()
		return s
	}
	if p == nil {
		return s
	}
	s.Running, s.PID, s.MemMB = true, p.PID, p.MemoryMB
	if !p.StartedAt.IsZero() {
		d := time.Since(p.StartedAt)
		s.StartedSec = int64(d.Seconds())
		s.Uptime = fmt.Sprintf("%dd %dh %dm", int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60)
	}
	s.Ready = m.Ready(ctx)
	if s.Ready {
		info, err := m.API.Info(ctx)
		if err != nil {
			s.APIError = err.Error()
			return s
		}
		met, err := m.API.Metrics(ctx)
		if err != nil {
			s.APIError = err.Error()
			return s
		}
		s.Info, s.Metrics = &info, &met
	}
	return s
}

// Start launches the server unless it's already running.
func (m *Manager) Start(ctx context.Context) error {
	if p, _ := m.Ctrl.Process(ctx); p != nil {
		return nil
	}
	if m.BeforeStart != nil {
		m.BeforeStart(ctx)
	}
	return m.Ctrl.Start(ctx)
}

// Stop saves the world, asks the server to shut down with a warning, waits for it
// to exit, and kills it if it doesn't.
func (m *Manager) Stop(ctx context.Context, reason string, progress func(string)) error {
	p, _ := m.Ctrl.Process(ctx)
	if p == nil {
		return nil
	}
	if m.Ready(ctx) {
		progress("Saving the world")
		if err := m.API.Save(ctx); err != nil {
			progress("Save failed (" + err.Error() + "); shutting down anyway")
		}
		if err := m.API.Shutdown(ctx, 5, reason); err == nil {
			progress("Waiting for the server to exit")
			wait := time.Duration(m.Cfg.StopWaitSeconds) * time.Second
			deadline := time.Now().Add(wait)
			for time.Now().Before(deadline) {
				if p, _ := m.Ctrl.Process(ctx); p == nil {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Second):
				}
			}
			progress("Server didn't exit in time; forcing it to stop")
		}
	}
	return m.Ctrl.Kill(ctx)
}

// WaitReady waits for the game port to open after a start.
func (m *Manager) WaitReady(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m.Ready(ctx) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(3 * time.Second):
		}
	}
	return false
}
