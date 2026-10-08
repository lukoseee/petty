// Command server runs the Unicloud HTTP API and/or the background worker pool.
//
//	server --mode=all     # API + workers in one process (default)
//	server --mode=api     # API only
//	server --mode=worker  # workers only
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"unicloud/internal/auth"
	"unicloud/internal/blobstore"
	"unicloud/internal/config"
	"unicloud/internal/crypto"
	"unicloud/internal/db"
	"unicloud/internal/db/dbq"
	httpapi "unicloud/internal/http"
	"unicloud/internal/media"
	"unicloud/internal/provider"
	"unicloud/internal/provider/dropbox"
	"unicloud/internal/worker"
)

func main() {
	mode := flag.String("mode", "all", "what to run: api | worker | all")
	flag.Parse()

	if err := run(*mode); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(mode string) error {
	runAPI, runWorker := mode == "api" || mode == "all", mode == "worker" || mode == "all"
	if !runAPI && !runWorker {
		return fmt.Errorf("invalid --mode %q (want api, worker or all)", mode)
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	defer pool.Close()
	if err := pingWithRetry(ctx, pool, log); err != nil {
		return err
	}
	if cfg.AutoMigrate {
		if err := db.Migrate(ctx, pool, log); err != nil {
			return err
		}
	}

	q := dbq.New(pool)
	authSvc, err := auth.NewService(q, cfg.SessionTTL)
	if err != nil {
		return err
	}
	box, err := crypto.NewBox(cfg.TokenEncKey)
	if err != nil {
		return err
	}
	accounts := provider.NewAccounts(q, box)

	dbx := dropbox.New(dropbox.Config{
		AppKey:       cfg.DropboxAppKey,
		AppSecret:    cfg.DropboxAppSecret,
		RedirectURI:  cfg.DropboxRedirectURI,
		AuthorizeURL: cfg.DropboxAuthorizeURL,
		APIURL:       cfg.DropboxAPIURL,
		ContentURL:   cfg.DropboxContentURL,
	})
	providers := provider.Registry{dropbox.Name: dbx}
	var connector provider.Connector
	if cfg.DropboxConfigured() {
		connector = dbx
	} else {
		log.Warn("Dropbox is not configured (DROPBOX_APP_KEY / DROPBOX_APP_SECRET / DROPBOX_REDIRECT_URI); linking is disabled")
	}

	blobs, err := blobstore.NewLocal(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("blobstore: %w", err)
	}
	mediaSvc := media.NewService(log, q, blobs, accounts, providers)

	g, ctx := errgroup.WithContext(ctx)

	var wake func()
	if runWorker {
		if err := checkBinaries(cfg.FFmpegPath, cfg.FFprobePath); err != nil {
			return err
		}
		pipeline := worker.NewPipeline(log, q, blobs, accounts, providers, &media.Processor{FFmpeg: cfg.FFmpegPath, FFprobe: cfg.FFprobePath})
		pool := worker.NewPool(log, worker.NewPGSource(q, 5), pipeline, worker.Config{
			Concurrency:  cfg.WorkerConcurrency,
			PollInterval: cfg.WorkerPollInterval,
			Housekeeping: pipeline.CleanupStaging,
		})
		wake = pool.Wake
		g.Go(func() error { return pool.Run(ctx) })
	}

	if runAPI {
		srv := httpapi.NewServer(log, httpapi.Options{
			FrontendURL:    cfg.FrontendURL,
			CookieSecure:   cfg.CookieSecure,
			SessionTTL:     cfg.SessionTTL,
			MaxUploadBytes: cfg.MaxUploadBytes,
		}, httpapi.Deps{
			Auth:      authSvc,
			Signer:    auth.NewSigner(cfg.StateSigningKey),
			Accounts:  accounts,
			Providers: providers,
			Connector: connector,
			Media:     mediaSvc,
			Wake:      wake,
		})
		handler, err := srv.Handler()
		if err != nil {
			return err
		}
		httpServer := &http.Server{
			Addr:              cfg.HTTPAddr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second, // uploads extend this per request
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
		g.Go(func() error {
			log.Info("http server listening", "addr", cfg.HTTPAddr, "mode", mode)
			if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
		g.Go(func() error {
			<-ctx.Done()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return httpServer.Shutdown(shutdownCtx)
		})
		g.Go(func() error { return purgeSessions(ctx, authSvc, log) })
	}

	err = g.Wait()
	log.Info("shut down")
	return err
}

func checkBinaries(names ...string) error {
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			return fmt.Errorf("%s not found (install ffmpeg or set FFMPEG_PATH/FFPROBE_PATH): %w", n, err)
		}
	}
	return nil
}

func pingWithRetry(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
	var err error
	for i := range 10 {
		if err = pool.Ping(ctx); err == nil {
			return nil
		}
		log.Warn("database not ready", "attempt", i+1, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("db: %w", err)
}

func purgeSessions(ctx context.Context, a *auth.Service, log *slog.Logger) error {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if n, err := a.PurgeExpired(ctx); err != nil {
				log.Warn("purge sessions", "err", err)
			} else if n > 0 {
				log.Info("purged expired sessions", "count", n)
			}
		}
	}
}
