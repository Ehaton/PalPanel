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
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/web"
)

// version is set at build time with -ldflags "-X main.version=..."
var version = "dev"

func main() {
	configPath := flag.String("config", "palpanel.json", "path to the config file (created with defaults if missing)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage:\n  palpanel [-config palpanel.json]\n  palpanel [-config palpanel.json] passwd <username>   reset a password\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("palpanel", version)
		return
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

	srv := &api.Server{Cfg: cfg, Store: st, Mgr: mgr, Jobs: jobs.New(st), Static: web.FS(), Version: version}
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
