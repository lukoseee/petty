// Command server runs the Petty HTTP API and/or the background worker pool.
//
//	server --mode=all     # API + workers in one process (default)
//	server --mode=api     # API only
//	server --mode=worker  # workers only
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"petty/internal/auth"
	"petty/internal/blobstore"
	"petty/internal/changes"
	"petty/internal/config"
	"petty/internal/crypto"
	"petty/internal/db"
	"petty/internal/db/dbq"
	httpapi "petty/internal/http"
	"petty/internal/media"
	"petty/internal/provider"
	"petty/internal/provider/box"
	"petty/internal/provider/dropbox"
	"petty/internal/provider/gdrive"
	"petty/internal/provider/onedrive"
	"petty/internal/worker"
)

// accessCheckInterval is how often Dropbox and Box accounts are synced to
// notice a deleted (or, on Box, trashed) folder that no webhook reports: a
// couple of cheap calls per account.
const accessCheckInterval = 30 * time.Second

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

	//loads all variables (provider secrets and app settings) from env
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	//create and set slogger
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	//shutdown gracefully on SIGINT/SIGTERM
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	//create db pool, ping 10 times, migrate if auto-migrate is on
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

	//create typed version of queries (q.InsertMedia)
	q := dbq.New(pool)

	//create crypto box for encrypting/decrypting refreshtokens
	tokenBox, err := crypto.NewBox(cfg.TokenEncKey)
	if err != nil {
		return err
	}

	accounts := provider.NewAccounts(q, tokenBox)

	// Every adapter is registered so files in linked accounts stay reachable;
	// only configured ones (client id, secret, redirect URI set) can link.
	dbx := dropbox.New(cfg.Providers[dropbox.Name])
	od := onedrive.New(cfg.Providers[onedrive.Name], accounts)
	gd := gdrive.New(cfg.Providers[gdrive.Name], accounts)
	bx := box.New(cfg.Providers[box.Name], accounts)
	adapters := map[string]interface {
		provider.StorageProvider
		provider.Connector
	}{
		dropbox.Name:  dbx,
		onedrive.Name: od,
		gdrive.Name:   gd,
		box.Name:      bx,
	}
	providers := provider.Registry{}
	connectors := map[string]provider.Connector{}
	for name, a := range adapters {
		providers[name] = a
		if _, ok := cfg.Providers[name]; ok {
			connectors[name] = a
		} else {
			prefix := strings.ToUpper(name)
			log.Info("storage provider not configured; linking is disabled", "provider", name,
				"env", prefix+"_CLIENT_ID / "+prefix+"_CLIENT_SECRET / "+prefix+"_REDIRECT_URI")
		}
	}

	//blob store for thumbnails and such files (local for now)
	blobs, err := blobstore.NewLocal(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("blobstore: %w", err)
	}

	//wrapper over media processing (ffmpeg, exif, etc.)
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
			Housekeeping: func(ctx context.Context) {
				pipeline.CleanupStaging(ctx)
				pipeline.ExpireLoginSessions(ctx)
			},
		})
		wake = pool.Wake
		g.Go(func() error { return pool.Run(ctx) })
	}

	if runAPI {
		signer := auth.NewSigner(cfg.StateSigningKey)
		// Change detection: webhooks and the fallback poll emit AccountChanged,
		// the dispatcher debounces them and syncs each account via Delta. It
		// runs with the API because webhooks arrive here; with a real queue
		// the dispatcher could hand off to the worker instead.
		syncer := changes.NewDeltaSyncer(log, accounts,
			map[string]provider.DeltaSource{dropbox.Name: dbx, onedrive.Name: od, gdrive.Name: gd, box.Name: bx},
			mediaSvc.Importer(wake))
		dispatcher := changes.NewSyncDispatcher(log, syncer, changes.DefaultDebounce)
		var notifiers []changes.ChangeNotifier
		if app, ok := cfg.Providers[dropbox.Name]; ok {
			notifiers = append(notifiers, dropbox.NewNotifier(log, app.ClientSecret, accounts, dispatcher))
		}
		// Providers that subscribe per account need a public URL for webhooks.
		notifyURL := func(name, path string) string {
			if cfg.WebhookBaseURL == "" {
				log.Info("WEBHOOK_BASE_URL not set; changes are only detected by polling", "provider", name)
				return ""
			}
			return cfg.WebhookBaseURL + path
		}
		// Secrets the providers echo in every notification.
		secret := func(label string) string { return base64.RawURLEncoding.EncodeToString(signer.Derive(label)) }
		if _, ok := cfg.Providers[onedrive.Name]; ok {
			notifiers = append(notifiers, onedrive.NewNotifier(log, od, accounts, dispatcher,
				notifyURL(onedrive.Name, onedrive.WebhookPath), secret("onedrive-webhook-client-state")))
		}
		if _, ok := cfg.Providers[gdrive.Name]; ok {
			notifiers = append(notifiers, gdrive.NewNotifier(log, gd, accounts, dispatcher,
				notifyURL(gdrive.Name, gdrive.WebhookPath), secret("gdrive-webhook-channel-token")))
		}
		if _, ok := cfg.Providers[box.Name]; ok {
			notifiers = append(notifiers, box.NewNotifier(log, bx, accounts, dispatcher,
				notifyURL(box.Name, box.WebhookPath),
				box.SignatureKeys{Primary: cfg.BoxWebhookPrimaryKey, Secondary: cfg.BoxWebhookSecondaryKey}))
		}
		poller := changes.NewPoller(log, accounts, dispatcher, notifiers, cfg.SyncPollInterval)
		// Deleting a Dropbox app folder unlinks the app without any webhook;
		// Box webhooks are not documented to fire for their own folder.
		poller.CheckAccessEvery(accessCheckInterval, dropbox.Name, box.Name)
		// Whatever finds an account's access gone (an upload, a quota read),
		// sync it now: that is what removes its photos where that applies.
		accounts.OnAccessLost(func(id uuid.UUID) {
			dispatcher.Dispatch(changes.AccountChanged{ProviderAccountID: id})
		})
		g.Go(func() error { return dispatcher.Run(ctx) })
		g.Go(func() error { return poller.Run(ctx) })

		var oidc *auth.OIDC
		if cfg.OIDC != nil {
			oidc = auth.NewOIDC(cfg.OIDC.Issuer, cfg.OIDC.ClientID, cfg.OIDC.ClientSecret, cfg.OIDC.RedirectURI)
		} else {
			log.Info("Keycloak client not configured; /auth/login returns 503",
				"env", "KEYCLOAK_CLIENT_ID / KEYCLOAK_CLIENT_SECRET")
		}
		srv := httpapi.NewServer(log, httpapi.Options{
			FrontendURL:    cfg.FrontendURL,
			MaxUploadBytes: cfg.MaxUploadBytes,
			SessionTTL:     cfg.SessionTTL,
			CookieSecure:   cfg.CookieSecure,
		}, httpapi.Deps{
			Signer:     signer,
			OIDC:       oidc,
			Q:          q,
			Accounts:   accounts,
			Providers:  providers,
			Connectors: connectors,
			Media:      mediaSvc,
			Wake:       wake,
			Notifiers:  notifiers,
			Changes:    dispatcher,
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
