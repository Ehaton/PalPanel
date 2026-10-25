// Command palpanel is a self-hosted admin panel for Palworld dedicated servers.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/api"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/auth"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/legacy"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/maint"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/mods"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/monitor"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/web"
)

// version is set at build time with -ldflags "-X main.version=..."
var version = "dev"

func main() {
	configPath := flag.String("config", "palpanel.json", "path to the config file (created with defaults if missing)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	logFile := flag.String("log", "", "append the log to this file instead of stderr (for services, whose console output is lost)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage:\n  palpanel [-config palpanel.json]\n  palpanel [-config palpanel.json] passwd <username>        reset a password\n  palpanel [-config palpanel.json] import-legacy <dir>     import the PowerShell panel's data\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("palpanel", version)
		return
	}
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		log.SetOutput(f)
	}

	cfg, created, err := config.Load(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if created {
		log.Printf("wrote default config to %s; review server.palDir and server.control, then restart", *configPath)
	}
	dataDir := cfg.DataDir
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(filepath.Dir(*configPath), dataDir)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dataDir, "palpanel.db"))
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer st.Close()

	if flag.Arg(0) == "import-legacy" {
		if flag.Arg(1) == "" {
			log.Fatal(`usage: palpanel import-legacy <folder of the PowerShell panel, e.g. C:\PalPanel>`)
		}
		rep, err := legacy.Import(context.Background(), flag.Arg(1), st, filepath.Join(dataDir, "mod-store"))
		for _, l := range rep.Lines {
			fmt.Println(l)
		}
		if err != nil {
			log.Fatal(err)
		}
		st.Audit(context.Background(), "console", "import legacy panel", flag.Arg(1), strings.Join(rep.Lines, "; "), "local")
		return
	}
	if flag.Arg(0) == "passwd" {
		if err := resetPassword(st, flag.Arg(1)); err != nil {
			log.Fatal(err)
		}
		return
	}

	if err := run(cfg, st, dataDir); err != nil {
		log.Fatal(err)
	}
}

func run(cfg config.Config, st *store.Store, dataDir string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := st.FailOrphanedJobs(ctx); err != nil {
		return err
	}
	mgr, err := server.NewManager(cfg.Server)
	if err != nil {
		return err
	}

	srv := buildServer(cfg, st, mgr, dataDir)
	if err := srv.Players.Seed(ctx); err != nil {
		log.Printf("seed player history: %v", err)
	}
	go srv.Monitor.Run(ctx)
	if n, err := st.CountUsers(ctx); err != nil {
		return err
	} else if n == 0 {
		// The first visitor needs this token, so a stranger who finds the port first can't claim the panel
		tokenFile := filepath.Join(dataDir, "setup-token.txt")
		srv.SetupToken = auth.NewToken()[:16]
		if err := os.WriteFile(tokenFile, []byte(srv.SetupToken+"\n"), 0o600); err != nil {
			return err
		}
		srv.OnSetupDone = func() { os.Remove(tokenFile) }
		log.Printf("first run: open the panel and create the owner account with setup token %s (also in %s)", srv.SetupToken, tokenFile)
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Hour):
				st.PruneSessions(context.Background())
			}
		}
	}()

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		log.Printf("PalPanel %s listening on %s (server control: %s)", version, cfg.Listen, cfg.Server.Control)
		errc <- hs.ListenAndServe()
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Print("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return hs.Shutdown(shutdownCtx)
	}
	return nil
}

// buildServer wires the services together.
func buildServer(cfg config.Config, st *store.Store, mgr *server.Manager, dataDir string) *api.Server {
	runner := jobs.New(st)
	ue := ue4ss.For(cfg.Server.PalDir)
	modMgr := &mods.Manager{Store: st, UE: ue, StoreDir: filepath.Join(dataDir, "mod-store")}
	playerSvc := players.New(st, ue, mgr.API)
	backupDir := cfg.BackupDir
	if backupDir == "" {
		backupDir = filepath.Join(dataDir, "backups")
	}
	maintSvc := &maint.Service{Store: st, Mgr: mgr, Jobs: runner, BackupDir: backupDir,
		Secrets: maint.Secrets{KeyFile: filepath.Join(dataDir, "secret.key")},
		Steam:   maint.SteamCMD{Dir: filepath.Join(dataDir, "steamcmd")}}
	// Mod files and the roles script can only change while the server is stopped
	mgr.BeforeStart = func(ctx context.Context) {
		if err := modMgr.Apply(ctx); err != nil {
			log.Printf("apply mods: %v", err)
		}
		if _, err := playerSvc.SyncRoles(ctx); err != nil {
			log.Printf("roles script: %v", err)
		}
	}
	mon := &monitor.Monitor{Store: st, Mgr: mgr, Players: playerSvc, Mods: modMgr, Maint: maintSvc, Jobs: runner,
		BootTimeout: 180 * time.Second, Interval: 10 * time.Second}
	return &api.Server{Cfg: cfg, Store: st, Mgr: mgr, Jobs: runner, Players: playerSvc, Mods: modMgr, Maint: maintSvc,
		Monitor: mon, Static: web.FS(), Version: version}
}

// resetPassword is the recovery path for a locked-out Owner: palpanel passwd <username>.
func resetPassword(st *store.Store, username string) error {
	if username == "" {
		return errors.New("usage: palpanel passwd <username>")
	}
	ctx := context.Background()
	u, err := st.UserByName(ctx, username)
	if err != nil {
		return fmt.Errorf("no user %q", username)
	}
	fmt.Fprint(os.Stderr, "New password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return err
	}
	pw := strings.TrimRight(line, "\r\n")
	if err := auth.CheckPasswordPolicy(pw); err != nil {
		return err
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	if err := st.UpdateUser(ctx, u.ID, u.Role, false, hash); err != nil {
		return err
	}
	st.DeleteUserSessions(ctx, u.ID)
	st.Audit(ctx, "console", "password reset", u.Username, "via palpanel passwd", "local")
	fmt.Fprintln(os.Stderr, "Password updated and the account re-enabled.")
	return nil
}
