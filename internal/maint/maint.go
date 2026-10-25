package maint

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

// Config is the Maintenance tab's schedule. Field names match the UI.
type Config struct {
	Restart struct {
		Enabled           bool   `json:"enabled"`
		Time              string `json:"time"`
		WarnMinutes       int    `json:"warnMinutes"`
		BackupFirst       bool   `json:"backupFirst"`
		UpdateIfAvailable bool   `json:"updateIfAvailable"`
	} `json:"restart"`
	Backup struct {
		Enabled  bool   `json:"enabled"`
		Time     string `json:"time"`
		KeepDays int    `json:"keepDays"`
		NASPath  string `json:"nasPath"`
		NASUser  string `json:"nasUser"`
	} `json:"backup"`
	Update struct {
		Enabled   bool   `json:"enabled"`
		Time      string `json:"time"`
		AutoApply bool   `json:"autoApply"`
	} `json:"update"`
}

// DefaultConfig is used until the schedule is saved.
func DefaultConfig() Config {
	var c Config
	c.Restart.Enabled, c.Restart.Time, c.Restart.WarnMinutes, c.Restart.BackupFirst, c.Restart.UpdateIfAvailable = true, "05:00", 10, true, true
	c.Backup.Enabled, c.Backup.Time, c.Backup.KeepDays = true, "04:00", 7
	c.Update.Enabled, c.Update.Time = true, "04:30"
	return c
}

var timeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// Validate rejects bad times and ranges.
func (c Config) Validate() error {
	for name, t := range map[string]string{"restart": c.Restart.Time, "backup": c.Backup.Time, "update": c.Update.Time} {
		if !timeRe.MatchString(t) {
			return fmt.Errorf("%s time must be HH:mm", name)
		}
	}
	if c.Restart.WarnMinutes < 0 || c.Restart.WarnMinutes > 60 {
		return errors.New("warning minutes must be 0-60")
	}
	if c.Backup.KeepDays < 1 || c.Backup.KeepDays > 365 {
		return errors.New("keep days must be 1-365")
	}
	if c.Backup.NASPath != "" {
		if _, _, _, err := (NAS{Path: c.Backup.NASPath}).parse(); err != nil {
			return err
		}
	}
	return nil
}

// Result is a job's last outcome.
type Result struct {
	At      string `json:"at"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// UpdateInfo is the last update check.
type UpdateInfo struct {
	Installed int64  `json:"installed"`
	Latest    int64  `json:"latest"`
	Available bool   `json:"available"`
	CheckedAt string `json:"checkedAt"`
}

type state struct {
	LastRun map[string]string `json:"lastRun"`
	Results map[string]Result `json:"results"`
	Update  *UpdateInfo       `json:"update"`
}

const (
	configKey = "maint.config"
	stateKey  = "maint.state"
	nasKey    = "maint.nasPassword"
)

// Service runs maintenance for one server.
type Service struct {
	Store     *store.Store
	Mgr       *server.Manager
	Jobs      *jobs.Runner
	Secrets   Secrets
	Steam     SteamCMD
	BackupDir string
	mu        sync.Mutex
}

// Config loads the saved schedule, or the defaults.
func (s *Service) Config(ctx context.Context) Config {
	c := DefaultConfig()
	s.Store.GetJSON(ctx, configKey, &c)
	return c
}

// SaveConfig validates and stores the schedule.
func (s *Service) SaveConfig(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return s.Store.SetJSON(ctx, configKey, c)
}

func (s *Service) state(ctx context.Context) state {
	st := state{LastRun: map[string]string{}, Results: map[string]Result{}}
	s.Store.GetJSON(ctx, stateKey, &st)
	if st.LastRun == nil {
		st.LastRun = map[string]string{}
	}
	if st.Results == nil {
		st.Results = map[string]Result{}
	}
	return st
}

func (s *Service) editState(ctx context.Context, fn func(*state)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state(ctx)
	fn(&st)
	if err := s.Store.SetJSON(ctx, stateKey, st); err != nil {
		log.Printf("maintenance state: %v", err)
	}
}

// Results returns each job's last outcome and the last update check.
func (s *Service) Results(ctx context.Context) (map[string]Result, *UpdateInfo) {
	st := s.state(ctx)
	return st.Results, st.Update
}

// SetNAS stores the share path and user, and the password when given (encrypted).
func (s *Service) SetNAS(ctx context.Context, path, user, password string) error {
	c := s.Config(ctx)
	c.Backup.NASPath, c.Backup.NASUser = strings.TrimSpace(path), strings.TrimSpace(user)
	if err := s.SaveConfig(ctx, c); err != nil {
		return err
	}
	if password != "" {
		sealed, err := s.Secrets.Seal(password)
		if err != nil {
			return err
		}
		return s.Store.SetJSON(ctx, nasKey, sealed)
	}
	return nil
}

// HasNASPassword reports whether a NAS password is saved.
func (s *Service) HasNASPassword(ctx context.Context) bool {
	var sealed string
	s.Store.GetJSON(ctx, nasKey, &sealed)
	return sealed != ""
}

func (s *Service) nas(ctx context.Context) (NAS, error) {
	c := s.Config(ctx)
	if c.Backup.NASPath == "" {
		return NAS{}, errors.New("no NAS path set")
	}
	var sealed string
	s.Store.GetJSON(ctx, nasKey, &sealed)
	if sealed == "" {
		return NAS{}, errors.New("NAS password not saved")
	}
	pw, err := s.Secrets.Open(sealed)
	if err != nil {
		return NAS{}, err
	}
	return NAS{Path: c.Backup.NASPath, User: c.Backup.NASUser, Password: pw}, nil
}

// TestNAS connects and writes a probe file.
func (s *Service) TestNAS(ctx context.Context) (string, error) {
	n, err := s.nas(ctx)
	if err != nil {
		return "", err
	}
	return n.Test()
}

// ---------- jobs ----------

// Job names the UI can run.
var jobNames = map[string]string{"backup": "Backing up", "check": "Checking for updates", "update": "Updating", "restart": "Restarting"}

// Run starts a maintenance job in the background.
func (s *Service) Run(name, username string) (int64, error) {
	var fn jobs.Func
	switch name {
	case "backup":
		fn = s.backupJob
	case "check":
		fn = s.checkJob
	case "update":
		fn = s.updateJob
	case "restart":
		fn = s.restartJob
	default:
		return 0, fmt.Errorf("unknown job %q", name)
	}
	return s.Jobs.Start(name, username, jobNames[name], func(ctx context.Context, progress func(string)) (string, error) {
		msg, err := fn(ctx, progress)
		r := Result{At: time.Now().Format("2006-01-02 15:04"), OK: err == nil, Message: msg}
		if err != nil {
			r.Message = err.Error()
		}
		s.editState(context.Background(), func(st *state) { st.Results[name] = r })
		return msg, err
	})
}

// warn announces an upcoming restart at the chosen minutes, then 5 and 1 minute out.
// With nobody online it returns immediately.
func (s *Service) warn(ctx context.Context, minutes int, reason string, progress func(string)) {
	if minutes <= 0 || !s.Mgr.Ready(ctx) {
		return
	}
	players, err := s.Mgr.API.Players(ctx)
	if err != nil || len(players) == 0 {
		return
	}
	marks := []int{minutes}
	for _, m := range []int{5, 1} {
		if m < minutes {
			marks = append(marks, m)
		}
	}
	for i, m := range marks {
		unit := "minutes"
		if m == 1 {
			unit = "minute"
		}
		progress(fmt.Sprintf("Warning players: %s in %d %s", reason, m, unit))
		s.Mgr.API.Announce(ctx, fmt.Sprintf("Server %s in %d %s.", reason, m, unit))
		next := 0
		if i+1 < len(marks) {
			next = marks[i+1]
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(m-next) * time.Minute):
		}
	}
}

func (s *Service) backupJob(ctx context.Context, progress func(string)) (string, error) {
	c := s.Config(ctx)
	if s.Mgr.Ready(ctx) {
		progress("Saving the world")
		if err := s.Mgr.API.Save(ctx); err == nil {
			time.Sleep(5 * time.Second)
		}
	}
	progress("Zipping the world save and config")
	zipPath, size, err := s.makeBackup()
	if err != nil {
		return "", err
	}
	s.prune(c.Backup.KeepDays)
	msg := fmt.Sprintf("Backup saved (%.1f MB)", float64(size)/(1<<20))
	if c.Backup.NASPath != "" {
		progress("Copying to the NAS")
		n, err := s.nas(ctx)
		if err == nil {
			err = n.Upload(zipPath, c.Backup.KeepDays)
		}
		if err != nil {
			return "", fmt.Errorf("%s, but the NAS copy failed: %v", msg, err)
		}
		msg += " and copied to the NAS"
	}
	return msg, nil
}

// makeBackup copies the save folder first (so the zip never reads files the server is
// writing), then zips it with the server's config files.
func (s *Service) makeBackup() (string, int64, error) {
	saved := filepath.Join(s.Mgr.Cfg.PalDir, "Pal", "Saved")
	tmp, err := os.MkdirTemp("", "palpanel-backup-")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(tmp)
	saveSrc := filepath.Join(saved, "SaveGames")
	err = filepath.WalkDir(saveSrc, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Palworld's own rolling snapshots; these zips replace them
		if d.IsDir() && strings.EqualFold(d.Name(), "backup") {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(saveSrc, p)
		return copyFile(p, filepath.Join(tmp, "SaveGames", rel))
	})
	if err != nil {
		return "", 0, fmt.Errorf("copy saves: %w", err)
	}
	for _, f := range []string{
		s.Mgr.Cfg.SettingsPath(),
		filepath.Join(filepath.Dir(s.Mgr.Cfg.SettingsPath()), "Engine.ini"),
		filepath.Join(s.Mgr.Cfg.PalDir, "Mods", "PalModSettings.ini"),
	} {
		if _, err := os.Stat(f); err == nil {
			copyFile(f, filepath.Join(tmp, "Config", filepath.Base(f)))
		}
	}
	if err := os.MkdirAll(s.BackupDir, 0o755); err != nil {
		return "", 0, err
	}
	out := filepath.Join(s.BackupDir, "palworld-"+time.Now().Format("2006-01-02_150405")+".zip")
	if err := zipDir(tmp, out); err != nil {
		os.Remove(out)
		return "", 0, err
	}
	st, err := os.Stat(out)
	if err != nil {
		return "", 0, err
	}
	return out, st.Size(), nil
}

func (s *Service) prune(keepDays int) {
	cutoff := time.Now().AddDate(0, 0, -keepDays)
	entries, _ := os.ReadDir(s.BackupDir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && isBackupName(e.Name()) && info.ModTime().Before(cutoff) {
			os.Remove(filepath.Join(s.BackupDir, e.Name()))
		}
	}
}

// Backup is a local backup file.
type Backup struct {
	Name   string  `json:"name"`
	SizeMB float64 `json:"sizeMB"`
	At     string  `json:"at"`
}

// Backups lists the newest local backups.
func (s *Service) Backups() []Backup {
	entries, _ := os.ReadDir(s.BackupDir)
	var infos []os.FileInfo
	for _, e := range entries {
		if info, err := e.Info(); err == nil && isBackupName(e.Name()) {
			infos = append(infos, info)
		}
	}
	sortNewestFirst(infos)
	out := []Backup{}
	for i, f := range infos {
		if i == 20 {
			break
		}
		out = append(out, Backup{Name: f.Name(), SizeMB: float64(int(float64(f.Size())/(1<<20)*10)) / 10, At: f.ModTime().Format("2006-01-02 15:04")})
	}
	return out
}

func (s *Service) updatesSupported() error {
	if s.Mgr.Cfg.Control == "docker" {
		return errors.New("updates aren't managed for Docker servers; pull a newer container image instead")
	}
	return nil
}

func (s *Service) check(ctx context.Context) (UpdateInfo, error) {
	if err := s.updatesSupported(); err != nil {
		return UpdateInfo{}, err
	}
	latest, err := s.Steam.LatestBuild(ctx)
	if err != nil {
		return UpdateInfo{}, err
	}
	u := UpdateInfo{Installed: InstalledBuild(s.Mgr.Cfg.PalDir), Latest: latest, CheckedAt: time.Now().Format("2006-01-02 15:04")}
	u.Available = u.Latest > u.Installed
	s.editState(ctx, func(st *state) { st.Update = &u })
	return u, nil
}

func describe(u UpdateInfo) string {
	if u.Available {
		return fmt.Sprintf("Update available: build %d -> %d", u.Installed, u.Latest)
	}
	return fmt.Sprintf("Up to date (build %d)", u.Installed)
}

func (s *Service) checkJob(ctx context.Context, progress func(string)) (string, error) {
	progress("Asking Steam for the latest build")
	u, err := s.check(ctx)
	if err != nil {
		return "", err
	}
	return describe(u), nil
}

// installUpdate assumes the server is stopped.
func (s *Service) installUpdate(ctx context.Context, progress func(string)) (string, error) {
	progress("Downloading the update with SteamCMD")
	if err := s.Steam.Update(ctx, s.Mgr.Cfg.PalDir); err != nil {
		return "", err
	}
	u, _ := s.check(ctx)
	return fmt.Sprintf("Updated to build %d", u.Installed), nil
}

func (s *Service) startAndWait(ctx context.Context, progress func(string)) error {
	progress("Starting the server")
	if err := s.Mgr.Start(ctx); err != nil {
		return err
	}
	progress("Waiting for the server to open its game port")
	if !s.Mgr.WaitReady(ctx, 180*time.Second) {
		return errors.New("the server didn't open its game port within 180 seconds")
	}
	return nil
}

func (s *Service) updateJob(ctx context.Context, progress func(string)) (string, error) {
	progress("Asking Steam for the latest build")
	u, err := s.check(ctx)
	if err != nil {
		return "", err
	}
	if !u.Available {
		return describe(u), nil
	}
	s.warn(ctx, s.Config(ctx).Restart.WarnMinutes, "updating", progress)
	if err := s.Mgr.Stop(ctx, "Server updating in 5 seconds", progress); err != nil {
		return "", err
	}
	msg, err := s.installUpdate(ctx, progress)
	if startErr := s.startAndWait(ctx, progress); startErr != nil && err == nil {
		err = startErr
	}
	return msg, err
}

func (s *Service) restartJob(ctx context.Context, progress func(string)) (string, error) {
	c := s.Config(ctx)
	parts := []string{"Restarted"}
	s.warn(ctx, c.Restart.WarnMinutes, "restarting for maintenance", progress)
	if c.Restart.BackupFirst {
		if msg, err := s.backupJob(ctx, progress); err != nil {
			parts = append(parts, "backup failed: "+err.Error())
		} else {
			parts = append(parts, msg)
		}
	}
	if err := s.Mgr.Stop(ctx, "Server restarting in 5 seconds", progress); err != nil {
		return "", err
	}
	if c.Restart.UpdateIfAvailable && s.updatesSupported() == nil {
		if u, err := s.check(ctx); err != nil {
			parts = append(parts, "update check skipped: "+err.Error())
		} else if u.Available {
			if msg, err := s.installUpdate(ctx, progress); err != nil {
				parts = append(parts, "update failed: "+err.Error())
			} else {
				parts = append(parts, msg)
			}
		} else {
			parts = append(parts, describe(u))
		}
	}
	if err := s.startAndWait(ctx, progress); err != nil {
		return strings.Join(parts, "; "), err
	}
	return strings.Join(parts, "; "), nil
}

// Tick starts jobs that are due. A 30-minute window lets a job start late if another is running.
func (s *Service) Tick(ctx context.Context) {
	c := s.Config(ctx)
	st := s.state(ctx)
	now := time.Now()
	today := now.Format("2006-01-02")
	due := []struct {
		name    string
		enabled bool
		at      string
		job     string
	}{
		{"backup", c.Backup.Enabled, c.Backup.Time, "backup"},
		{"update", c.Update.Enabled, c.Update.Time, map[bool]string{true: "update", false: "check"}[c.Update.AutoApply]},
		{"restart", c.Restart.Enabled, c.Restart.Time, "restart"},
	}
	for _, d := range due {
		if !d.enabled || st.LastRun[d.name] == today || s.Jobs.Current() != nil {
			continue
		}
		t, err := time.ParseInLocation("15:04", d.at, time.Local)
		if err != nil {
			continue
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, time.Local)
		if now.Before(at) || now.After(at.Add(30*time.Minute)) {
			continue
		}
		if _, err := s.Run(d.job, "schedule"); err != nil {
			continue
		}
		name := d.name
		s.editState(ctx, func(st *state) { st.LastRun[name] = today })
	}
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func zipDir(src, dst string) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(w, in)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
