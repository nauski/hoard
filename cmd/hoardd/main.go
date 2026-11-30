// Command hoardd is the hoard central backup server: it exposes a control API
// and dashboard, mirrors the local (hot) restic repo that clients push to up to
// an IDrive e2 (cold) repo on a schedule, verifies integrity, applies
// retention, and alerts on failures or stale clients.
//
// It intentionally does NOT run the restic REST server itself — run restic's
// rest-server alongside it (see README) so clients have a push target. hoardd
// reads and mirrors the repo that rest-server writes.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"github.com/nauski/hoard/internal/version"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nauski/hoard/internal/api"
	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/scheduler"
	"github.com/nauski/hoard/internal/state"
)

//go:embed all:web
var webFiles embed.FS

func main() {
	cfgPath := flag.String("config", "/data/hoard.json", "path to config file")
	resticBin := flag.String("restic", "restic", "path to restic binary")
	debug := flag.Bool("debug", false, "verbose logging")
	initRepos := flag.Bool("init", false, "initialize hot and cold repos if missing, then exit")
	showVer := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVer {
		fmt.Println("hoardd", version.Version)
		return
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log) // the restic client logs its automatic unlocks here

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}

	if *initRepos {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := restic.New(*resticBin, cfg.Hot).EnsureInit(ctx); err != nil {
			log.Error("init hot repo", "err", err)
			os.Exit(1)
		}
		for _, o := range cfg.Offsite {
			if _, err := restic.New(*resticBin, o.Repo).InitLike(ctx, &cfg.Hot); err != nil {
				log.Error("init offsite repo", "storage", o.Label, "err", err)
				os.Exit(1)
			}
		}
		log.Info("repos initialized")
		return
	}

	store, err := state.Load(cfg.StatePath)
	if err != nil {
		log.Error("load state", "err", err)
		os.Exit(1)
	}

	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		log.Error("web assets", "err", err)
		os.Exit(1)
	}

	// Live, persistable config: GUI edits swap it in and write it back to the
	// config file. The scheduler and API build restic clients from this store on
	// each op, so repo/endpoint/credential changes apply without a restart. The
	// API server doubles as the alert Notifier for the scheduler.
	cfgStore := config.NewStore(cfg, *cfgPath)
	// Keep rest-server's login file in step with the enrolled clients.
	if cfg.PrivateRepos {
		if err := cfg.WriteHtpasswd(); err != nil {
			log.Error("write rest-server login file", "err", err)
		}
	}
	if cfg.DashboardPassword == "" {
		log.Warn("the dashboard has no password: anyone who can reach this port can read and delete backups; set one in Settings or HOARD_DASHBOARD_PASSWORD")
	}
	sched := scheduler.New(cfgStore, *resticBin, store, log)
	srv := api.New(cfgStore, *resticBin, sched, store, log, sub)
	sched.SetNotifier(srv)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go sched.Run(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("http server", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}
