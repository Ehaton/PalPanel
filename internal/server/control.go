// Package server starts, stops, and inspects the Palworld dedicated server.
package server

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
)

// Proc describes the running game process.
type Proc struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"startedAt"`
	MemoryMB  int       `json:"memoryMB"`
}

// Controller is one way of running the server.
type Controller interface {
	// Start launches the server; it returns once the launch is requested.
	Start(ctx context.Context) error
	// Kill stops the server immediately, without saving.
	Kill(ctx context.Context) error
	// Process returns the running server, or nil when it isn't running.
	Process(ctx context.Context) (*Proc, error)
}

// NewController builds the controller selected by cfg.Control.
func NewController(cfg config.Server) (Controller, error) {
	switch cfg.Control {
	case "windows-task":
		return &windowsTask{cfg: cfg}, nil
	case "systemd":
		return &systemd{cfg: cfg}, nil
	case "docker":
		return &docker{cfg: cfg}, nil
	case "process":
		return &process{cfg: cfg}, nil
	}
	return nil, fmt.Errorf("unknown control %q", cfg.Control)
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// ---------- Windows scheduled task ----------

type windowsTask struct{ cfg config.Server }

func (w *windowsTask) Start(ctx context.Context) error {
	_, err := run(ctx, "schtasks", "/Run", "/TN", w.cfg.TaskName)
	return err
}

func (w *windowsTask) Kill(ctx context.Context) error {
	run(ctx, "schtasks", "/End", "/TN", w.cfg.TaskName) // fails harmlessly when not running
	// The task's PalServer.exe launcher spawns the real server process; end both
	for _, name := range []string{"PalServer.exe", w.cfg.ProcessName} {
		if p, _ := findProcess(name); p != nil {
			killPID(ctx, p.PID)
		}
	}
	return nil
}

func (w *windowsTask) Process(ctx context.Context) (*Proc, error) {
	return findProcess(w.cfg.ProcessName)
}

// ---------- systemd ----------

type systemd struct{ cfg config.Server }

func (s *systemd) Start(ctx context.Context) error {
	_, err := run(ctx, "systemctl", "start", s.cfg.ServiceName)
	return err
}

func (s *systemd) Kill(ctx context.Context) error {
	_, err := run(ctx, "systemctl", "stop", s.cfg.ServiceName)
	return err
}

func (s *systemd) Process(ctx context.Context) (*Proc, error) { return findProcess(s.cfg.ProcessName) }

// ---------- Docker ----------

type docker struct{ cfg config.Server }

func (d *docker) Start(ctx context.Context) error {
	_, err := run(ctx, "docker", "start", d.cfg.Container)
	return err
}

func (d *docker) Kill(ctx context.Context) error {
	_, err := run(ctx, "docker", "stop", "-t", "10", d.cfg.Container)
	return err
}

func (d *docker) Process(ctx context.Context) (*Proc, error) {
	out, err := run(ctx, "docker", "inspect", "-f", "{{.State.Running}}|{{.State.Pid}}|{{.State.StartedAt}}", d.cfg.Container)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 3 || f[0] != "true" {
		return nil, nil
	}
	pid, _ := strconv.Atoi(f[1])
	started, _ := time.Parse(time.RFC3339Nano, f[2])
	return &Proc{PID: pid, StartedAt: started}, nil
}

// ---------- plain process ----------

type process struct {
	cfg config.Server
	mu  sync.Mutex
	cmd *exec.Cmd
}

func (p *process) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Not tied to ctx: the server must outlive the request that started it
	cmd := exec.Command(p.cfg.Command[0], p.cfg.Command[1:]...)
	cmd.Dir = p.cfg.WorkDir
	if cmd.Dir == "" {
		cmd.Dir = filepath.Dir(p.cfg.Command[0])
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	p.cmd = cmd
	go cmd.Wait()
	return nil
}

func (p *process) Kill(ctx context.Context) error {
	p.mu.Lock()
	if p.cmd != nil && p.cmd.Process != nil {
		p.cmd.Process.Kill()
		p.cmd = nil
	}
	p.mu.Unlock()
	if pr, _ := findProcess(p.cfg.ProcessName); pr != nil {
		killPID(ctx, pr.PID)
	}
	return nil
}

func (p *process) Process(ctx context.Context) (*Proc, error) { return findProcess(p.cfg.ProcessName) }
