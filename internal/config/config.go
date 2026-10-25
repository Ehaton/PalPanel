// Package config loads PalPanel's JSON config file, creating one with
// platform-appropriate defaults on first run.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Server describes the Palworld dedicated server PalPanel manages.
type Server struct {
	// PalDir is the server install folder (the one containing PalServer.exe or PalServer.sh).
	PalDir string `json:"palDir"`
	// Control selects how the server is started and stopped:
	// "windows-task", "systemd", "docker", or "process".
	Control     string   `json:"control"`
	TaskName    string   `json:"taskName,omitempty"`
	ServiceName string   `json:"serviceName,omitempty"`
	Container   string   `json:"container,omitempty"`
	Command     []string `json:"command,omitempty"`
	WorkDir     string   `json:"workDir,omitempty"`
	// ProcessName is the game executable name used to find the running server.
	ProcessName string `json:"processName,omitempty"`
	GamePort    int    `json:"gamePort"`
	// RESTURL is the base URL of Palworld's REST API (RESTAPIEnabled=True).
	RESTURL string `json:"restUrl"`
	// AdminPassword overrides the AdminPassword read from PalWorldSettings.ini.
	AdminPassword string `json:"adminPassword,omitempty"`
	// StopWaitSeconds is how long a graceful shutdown may take before the process is killed.
	StopWaitSeconds int `json:"stopWaitSeconds"`
}

// Config is the whole palpanel.json file.
type Config struct {
	Listen  string `json:"listen"`
	DataDir string `json:"dataDir"`
	// CookieSecure marks session cookies Secure; enable when served over HTTPS.
	CookieSecure bool `json:"cookieSecure"`
	// TrustProxy uses CF-Connecting-IP / X-Forwarded-For for client IPs.
	// Only enable behind a reverse proxy or tunnel you control.
	TrustProxy bool `json:"trustProxy"`
	// BackupDir holds local backup zips; empty means <dataDir>/backups.
	BackupDir string `json:"backupDir,omitempty"`
	Server    Server `json:"server"`
}

// Defaults returns a config suited to the current platform.
func Defaults() Config {
	c := Config{
		Listen:  ":8090",
		DataDir: "data",
		Server: Server{
			GamePort:        8211,
			RESTURL:         "http://127.0.0.1:8212",
			StopWaitSeconds: 60,
		},
	}
	if runtime.GOOS == "windows" {
		c.Server.PalDir = `C:\Program Files (x86)\Steam\steamapps\common\PalServer`
		c.Server.Control = "windows-task"
		c.Server.TaskName = "PalworldServer"
		c.Server.ProcessName = "PalServer-Win64-Shipping-Cmd.exe"
	} else {
		home, _ := os.UserHomeDir()
		c.Server.PalDir = filepath.Join(home, "Steam", "steamapps", "common", "PalServer")
		c.Server.Control = "systemd"
		c.Server.ServiceName = "palworld"
		c.Server.ProcessName = "PalServer-Linux-Shipping"
	}
	return c
}

// Load reads path, or writes and returns defaults when it doesn't exist.
// created reports whether a new file was written.
func Load(path string) (cfg Config, created bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cfg = Defaults()
		out, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
			return cfg, false, fmt.Errorf("write default config: %w", err)
		}
		return cfg, true, nil
	}
	if err != nil {
		return cfg, false, err
	}
	cfg = Defaults()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, false, fmt.Errorf("parse %s: %w", path, err)
	}
	return cfg, false, cfg.Validate()
}

// Validate checks the fields PalPanel can't run without.
func (c Config) Validate() error {
	switch c.Server.Control {
	case "windows-task":
		if c.Server.TaskName == "" {
			return errors.New("server.taskName is required for windows-task control")
		}
	case "systemd":
		if c.Server.ServiceName == "" {
			return errors.New("server.serviceName is required for systemd control")
		}
	case "docker":
		if c.Server.Container == "" {
			return errors.New("server.container is required for docker control")
		}
	case "process":
		if len(c.Server.Command) == 0 {
			return errors.New("server.command is required for process control")
		}
	default:
		return fmt.Errorf("unknown server.control %q (use windows-task, systemd, docker, or process)", c.Server.Control)
	}
	if c.Server.GamePort <= 0 || c.Server.GamePort > 65535 {
		return errors.New("server.gamePort must be a valid port")
	}
	return nil
}

// SettingsPath returns the server's PalWorldSettings.ini, picking the
// WindowsServer or LinuxServer folder that exists.
func (s Server) SettingsPath() string {
	base := filepath.Join(s.PalDir, "Pal", "Saved", "Config")
	for _, dir := range []string{"WindowsServer", "LinuxServer"} {
		p := filepath.Join(base, dir, "PalWorldSettings.ini")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(base, "WindowsServer", "PalWorldSettings.ini")
	}
	return filepath.Join(base, "LinuxServer", "PalWorldSettings.ini")
}
