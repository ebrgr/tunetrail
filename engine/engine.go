package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/logger"
	mbz "github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	relaypolicy "github.com/ebrgr/tunetrail/internal/relay/policy"
	"github.com/ebrgr/tunetrail/internal/relayoutbox"
	"github.com/ebrgr/tunetrail/internal/updatecheck"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/ebrgr/tunetrail/internal/webassets"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog"
)

func initLogger(getenv func(string) string, version string, w io.Writer) (*zerolog.Logger, context.Context, error) {
	if err := cfg.Load(getenv, version); err != nil {
		return nil, nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	// Set the level before the first Get, which builds the logger with it, so that the next lines
	// follow the configuration too (#163).
	logger.SetBaseLevel(zerolog.Level(cfg.LogLevel())) //nolint:gosec // the configuration accepts only levels from -1 to 4
	l := logger.Get()

	output := w
	if cfg.StructuredLogging() {
		l.Debug().Msg("Engine: Enabling structured logging")
	} else {
		l.Debug().Msg("Engine: Enabling console logging")
		output = zerolog.ConsoleWriter{
			Out:        w,
			TimeFormat: time.RFC3339,
			FormatMessage: func(i any) string {
				return fmt.Sprintf("\u001b[30;1m>\u001b[0m %s |", i)
			},
		}
	}
	// ISSUE-294: the logger accepts every level and the zerolog global level filters,
	// so the administration can change it at runtime without reassigning the logger.
	// Capture also keeps each line as JSON in memory for /admin/logs.
	*l = l.Level(zerolog.TraceLevel).Output(logger.Capture(logger.Recent(), output))
	// Route standard-library log output (goose migrations, net/http server
	// errors) through the same configured logger (ISSUE-112).
	logger.RedirectStdLog()

	ctx := logger.NewContext(l)
	l.Info().Msgf("TuneTrail %s", version)
	// Reported here, once per start, because cfg.Load runs before the logger is configured.
	for _, notice := range cfg.DeprecationNotices() {
		l.Warn().Msg(notice)
	} // product name in the startup log (ISSUE-111)
	return l, ctx, nil
}

// relayRuntime binds the real probe and shared diagnostic limiter for every engine store, with
// the relay network policy of the configuration (#158).
func relayRuntime() sqlite.RelayRuntime {
	allowHTTP, allowPrivate := cfg.RelayNetworkPolicy()
	userAgent := cfg.UserAgent()
	return sqlite.RelayRuntime{
		AllowHTTP:    allowHTTP,
		AllowPrivate: allowPrivate,
		Probe: func(ctx context.Context, p relaypolicy.NetworkPolicy, url, token string) error {
			_, err := relay.NewDeliverer(userAgent, p, nil).Test(ctx, url, token)
			return err
		},
		Log: relay.LogDiagnostic,
	}
}

// connectDB reports failures without creating an empty replacement and binds runtime before use.
func connectDB(l *zerolog.Logger) (db.DB, error) {
	l.Debug().Msg("Engine: Initializing database connection")
	var store *sqlite.Sqlite
	var err error
	// Retry only transient SQLite busy or locked errors; fail closed otherwise.
	for attempt := range 3 {
		store, err = sqlite.New(cfg.ConfigDir())
		if err == nil {
			break
		}
		var sqliteErr interface{ Code() int }
		if !errors.As(err, &sqliteErr) || (sqliteErr.Code()&255 != 5 && sqliteErr.Code()&255 != 6) {
			break
		}
		if attempt < 2 {
			time.Sleep(time.Second)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("database initialization: %w", err)
	}
	// Bind external operations before any worker or handler can use the store.
	if err := store.ConfigureRelayRuntime(relayRuntime()); err != nil {
		store.Close(context.Background())
		return nil, fmt.Errorf("database relay runtime: %w", err)
	}
	l.Info().Msg("Engine: Database connection established")
	return store, nil
}

// runStartupTask runs one background task and logs its final error with its name, leaving the server
// running. A task ended by the shutdown is not a failure (#86).
func runStartupTask(ctx context.Context, name string, task func(context.Context) error) {
	err := task(ctx)
	// Drivers may report the interruption with an error of their own, so the context decides.
	if err == nil || ctx.Err() != nil {
		return
	}
	logger.FromContext(ctx).Error().Err(err).Str("task", name).Msg("Engine: Startup task failed")
}

// Run starts TuneTrail and owns its background tasks through shutdown.
func Run(
	getenv func(string) string,
	w io.Writer,
	version string,
) error {
	// Validate the external distribution before opening or migrating the data directory.
	if _, err := webassets.Current(); err != nil {
		return err
	}
	l, ctx, err := initLogger(getenv, version, w)
	if err != nil {
		return fmt.Errorf("Engine: %w", err)
	}

	l.Debug().Msg("Engine: Starting application initialization")

	// New data folders are private to the server account; an existing one keeps its mode (#91).
	l.Debug().Msgf("Engine: Checking config directory: %s", cfg.ConfigDir())
	_, err = os.Stat(cfg.ConfigDir())
	if err != nil {
		l.Info().Msgf("Engine: Creating config directory: %s", cfg.ConfigDir())
		err = os.MkdirAll(cfg.ConfigDir(), 0700)
		if err != nil {
			l.Fatal().Err(err).Msg("Engine: Failed to create config directory")
			return err
		}
	}
	f, err := os.CreateTemp(cfg.ConfigDir(), ".tunetrail_perm_check_*")
	if err != nil {
		l.Fatal().Err(err).Msg("Engine: Config directory is not writable")
		return err
	}
	f.Close()
	os.Remove(f.Name()) //nolint:errcheck // an empty leftover file is harmless; the directory is writable
	l.Info().Msgf("Engine: Using config directory: %s", cfg.ConfigDir())
	// Refuse to start when another server holds the same data directory (ISSUE-111).
	if instanceLock, err = acquireInstanceLock(cfg.ConfigDir()); err != nil {
		return err
	}

	l.Debug().Msgf("Engine: Checking import directory: %s", path.Join(cfg.ConfigDir(), "import"))
	_, err = os.Stat(path.Join(cfg.ConfigDir(), "import"))
	if err != nil {
		l.Info().Msgf("Engine: Creating import directory: %s", path.Join(cfg.ConfigDir(), "import"))
		err = os.Mkdir(path.Join(cfg.ConfigDir(), "import"), 0700)
		if err != nil {
			l.Fatal().Err(err).Msg("Engine: Failed to create import directory")
			return err
		}
	}

	if cfg.SqliteEnabled() {
		l.Info().Msg("Engine: The environment variable " + cfg.SQLITE_ENABLED + " is no longer needed and can be removed.")
	}

	store, err := connectDB(l)
	if err != nil {
		return err
	}
	defer store.Close(ctx)

	l.Debug().Msg("Engine: Checking for default user")
	// Preserve configured defaults, but never elevate an existing account automatically.
	userCount, err := store.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count startup accounts: %w", err)
	}
	if userCount < 1 {
		// A fresh database refuses a configured identity that breaks the profile address rules
		// instead of creating an account outside them (ISSUE-275). Existing databases skip this.
		if err := validateDefaultAccount(cfg.DefaultUsername(), cfg.DefaultPassword()); err != nil {
			return err
		}
		apikey, err := utils.GenerateRandomString(48)
		if err != nil {
			return err
		}
		created, err := store.BootstrapAdministrator(ctx, db.BootstrapAdminOpts{Username: cfg.DefaultUsername(), Password: cfg.DefaultPassword(), APIKey: apikey})
		if err != nil {
			return fmt.Errorf("bootstrap administrator: %w", err)
		}
		if created {
			l.Info().Msg("Engine: Default administrator created")
		}
	}
	administrator, err := store.GetAdminUser(ctx)
	if err != nil {
		return err
	}
	if administrator == nil {
		l.Error().Msg("Engine: Accounts exist without an administrator; operator must recover access locally")
	} else if usesDefaultPassword(administrator.Password) {
		// Warn only, never force a change (ISSUE-275, decision-019).
		admin.MarkDefaultPassword(administrator.ID)
		l.Warn().Msgf("Engine: Administrator '%s' still uses the default password; change it in Account settings", administrator.Username)
	}

	if cfg.ForceTZ() != nil {
		l.Debug().Msgf("Engine: Forcing the use of timezone '%s'", cfg.ForceTZ().String())
	}

	l.Debug().Msg("Engine: Initializing MusicBrainz client")
	var mbzC mbz.MusicBrainzCaller
	if !cfg.MusicBrainzDisabled() {
		mbzC = mbz.NewMusicBrainzClient(mbz.ClientOpts{
			URL:       cfg.MusicBrainzUrl(),
			UserAgent: cfg.UserAgent(),
			RateLimit: cfg.MusicBrainzRateLimit(),
		})
		l.Info().Msg("Engine: MusicBrainz client initialized")
	} else {
		mbzC = &mbz.MbzErrorCaller{}
		l.Warn().Msg("Engine: MusicBrainz client disabled")
	}

	l.Debug().Msg("Engine: Initializing image sources")
	imageSources := images.NewConfiguredRegistry(images.ImageSourceOpts{
		EnableCAA:      !cfg.CoverArtArchiveDisabled(),
		EnableDeezer:   !cfg.DeezerDisabled(),
		EnableSubsonic: cfg.SubsonicEnabled(),
		EnableLastFM:   cfg.LastFMApiKey() != "",
		UserAgent:      cfg.UserAgent(),
		LastFMApiKey:   cfg.LastFMApiKey(),
		SubsonicURL:    cfg.SubsonicUrl(),
		SubsonicParams: cfg.SubsonicParams(),
	})
	// The engine owns the provider queues even if later startup steps fail.
	defer imageSources.Shutdown()
	l.Info().Msg("Engine: Image sources initialized")

	if len(cfg.AllowedOrigins()) == 0 || cfg.AllowedOrigins()[0] == "" {
		l.Info().Msgf("Engine: Using default CORS policy")
	} else {
		l.Info().Msgf("Engine: CORS policy: Allowing origins: %v", cfg.AllowedOrigins())
	}

	l.Debug().Msg("Engine: Setting up HTTP server")

	var ready atomic.Bool
	mux := chi.NewRouter()
	mux.Use(middleware.WithRequestID)
	mux.Use(middleware.Logger(l))
	mux.Use(chimiddleware.Recoverer)
	// The limits per client read RemoteAddr, which only a configured proxy can change (#115).
	mux.Use(middleware.ClientAddress(cfg.TrustedProxies(), l))
	// Shutdown does not cancel active requests, so live streams get their own signal (ISSUE-084).
	streamCtx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	// #158: the only image cache of the server. Every package that saves or reads covers receives
	// this value, so they share the folder, publication gate and download identification.
	imageCache := imagecache.NewWithUserAgent(cfg.ConfigDir(), cfg.UserAgent())
	imports := newImporter(imageCache)
	// Pages without an image ask this fetcher; it stays idle until the startup import is settled.
	imageFetcher := catalog.NewImageFetcher(store, imageSources, importer.PackageRestoreActive)
	playbackStore, ok := store.(catalog.PlaybackStore)
	if !ok {
		return errors.New("store does not support playing now")
	}
	playback := catalog.NewPlaybackResolver(playbackStore, mbzC, imageSources, imageCache)
	// #156: build the login comparison hash now, so that the first login takes as long as any other.
	utils.DummyPasswordHash()
	// #156: the page that confirms an import and the worker that runs it share this signal.
	reconciliationWake := make(chan struct{}, 1)
	bindRoutes(mux, &ready, store, mbzC, imageFetcher, playback, imageSources, imageCache, imports, reconciliationWake, cfg.ForceTZ(), streamCtx)

	httpServer := newHTTPServer(cfg.ListenAddr(), mux)
	httpServer.RegisterOnShutdown(stopStreams)

	// Lift startup-dependent relay pauses before any submission handler can observe the database.
	relayStore, ok := store.(relayStartupStore)
	if !ok {
		return errors.New("durable relay store unavailable")
	}
	if err := relayStore.ActivateRelayDelivery(ctx); err != nil {
		return fmt.Errorf("activate durable relay: %w", err)
	}
	// The diagnostics reporter owns its timer and never wakes the workers.
	workers := &logger.Workers{}
	workerBase := logger.WithWorkers(ctx, workers)
	reportCtx, stopReporting := context.WithCancel(ctx)
	reportDone := make(chan struct{})
	go func() {
		defer close(reportDone)
		workers.Run(reportCtx)
	}()
	defer func() {
		stopReporting()
		<-reportDone
	}()
	relayCtx, cancelRelay := context.WithCancel(workerBase)
	defer cancelRelay()
	claimCtx, stopClaims := context.WithCancel(relayCtx)
	defer stopClaims()
	relayDone := relayoutbox.Run(relayCtx, claimCtx, relayStore, cfg.UserAgent())
	// Configure the enrichment gate before the server begins accepting receipts.
	ingestCtx, stopIngest := context.WithCancel(workerBase)
	defer stopIngest()
	enrichmentDone := startEnrichment(ingestCtx, store, mbzC)
	ingestDone := startIngestRecovery(ingestCtx, store, mbzC)
	pendingIdentityDone := startPendingIdentityRecovery(ingestCtx, store, mbzC, pendingIdentityRecoveryInterval)
	// Confirmed reconciliation work resumes independently of requests and metadata enrichment.
	reconciliationDone := startReconciliation(ingestCtx, store, reconciliationWake)
	// Retention runs after the server has had time to start serving requests.
	retentionDone := startRetention(ingestCtx, store)
	// Notices are answered at once; their external lookups run here and end with the receipts (#102).
	playback.Start(ingestCtx)
	serveErr := make(chan error, 1)
	go func() {
		ready.Store(true)
		l.Info().Msgf("Engine: Listening on %s", cfg.ListenAddr())
		serveErr <- httpServer.ListenAndServe()
	}()

	l.Info().Msg("Engine: Beginning startup tasks...")
	// The shutdown cancels these tasks before the database closes (#86).
	tasksCtx, stopTasks := context.WithCancel(ctx)
	var subsonicProbe sync.WaitGroup
	defer func() {
		stopTasks()
		subsonicProbe.Wait()
	}()

	// The optional connection check never gates readiness or provider registration.
	if cfg.SubsonicEnabled() {
		subsonicProbe.Go(func() { checkSubsonicConnection(tasksCtx) })
	}

	// #141: ask GitHub for a newer release in the background; no page or startup step waits for it.
	if cfg.CheckUpdates() {
		go updatecheck.Run(tasksCtx)
	}

	l.Debug().Msg("Engine: Checking import configuration")
	// The cover search starts after the folder import, so it cannot give a restored item a guessed
	// cover before the package puts back the original one (ISSUE-103).
	go func() {
		// An unfinished package would find guessed covers in place on the next start and keep them.
		if !cfg.SkipImport() && RunImporter(l, store, mbzC, imports) {
			l.Warn().Msg("Engine: Missing image search skipped until the image package finishes loading or is removed")
			return
		}
		imageFetcher.Start(logger.NewContext(l))
		if !cfg.BackfillMediaOnStartup() {
			l.Info().Msg("Engine: Startup image backfill is disabled")
			return
		}
		l.Info().Msg("Engine: Attempting to fetch missing artist images")
		go runStartupTask(tasksCtx, "missing artist images", func(ctx context.Context) error {
			return catalog.FetchMissingArtistImages(ctx, store, imageSources)
		})
		l.Info().Msg("Engine: Attempting to fetch missing album images")
		go runStartupTask(tasksCtx, "missing album images", func(ctx context.Context) error {
			return catalog.FetchMissingAlbumImages(ctx, store, imageSources)
		})
	}()

	l.Info().Msg("Engine: Pruning orphaned images")
	go runStartupTask(tasksCtx, "orphaned images", func(ctx context.Context) error {
		return catalog.PruneOrphanedImages(ctx, store, imageCache)
	})
	l.Info().Msg("Engine: Checking image cache migration status")
	go runStartupTask(tasksCtx, "image cache migration", func(ctx context.Context) error {
		return catalog.MigrateImageCache(ctx, store, imageCache)
	})
	if cfg.BackfillMediaOnStartup() {
		l.Info().Msg("Engine: Running duration backfill task")
		go runStartupTask(tasksCtx, "track durations", func(ctx context.Context) error {
			return catalog.BackfillTrackDurationsFromMusicBrainz(ctx, store, mbzC)
		})
	} else {
		l.Info().Msg("Engine: Startup duration backfill is disabled")
	}

	l.Info().Msg("Engine: Initialization finished")
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)
	var runErr error
	select {
	case <-quit:
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	ready.Store(false)
	l.Info().Msg("Engine: Received server shutdown notice")

	// Share one deadline across admission and workers after the shutdown signal.
	started := time.Now()
	stopClaims()
	stopIngest()
	stopTasks()
	grace := time.AfterFunc(time.Until(started.Add(4*time.Second)), cancelRelay)
	defer grace.Stop()
	admissionCtx, stopAdmission := context.WithDeadline(context.WithoutCancel(ctx), started.Add(4*time.Second))
	if err := httpServer.Shutdown(admissionCtx); err != nil {
		runErr = errors.Join(runErr, err, httpServer.Close())
	}
	stopAdmission()
	workerCtx, stopWaiting := context.WithDeadline(context.WithoutCancel(ctx), started.Add(8*time.Second))
	defer stopWaiting()
	for _, worker := range []struct {
		name string
		done <-chan struct{}
	}{
		{"relay delivery", relayDone},
		{"receipt recovery", ingestDone},
		{"pending identity recovery", pendingIdentityDone},
		{"enrichment", enrichmentDone},
		{"reconciliation", reconciliationDone},
		{"retention", retentionDone},
		{"image lookup", imageFetcher.Shutdown()},
		{"now playing", playback.Shutdown()},
	} {
		select {
		case <-worker.done:
		case <-workerCtx.Done():
			l.Warn().Str("worker", worker.name).Msg("Engine: Worker did not stop before shutdown deadline")
		}
	}
	mbzC.Shutdown()
	if runErr == nil {
		l.Info().Msg("Engine: Shutdown successful")
	}
	return runErr
}

// checkSubsonicConnection reports the result of one startup probe without exposing credentials.
func checkSubsonicConnection(ctx context.Context) {
	// Use the same client identification as the configured Subsonic image provider.
	err := images.TestSubsonic(ctx, cfg.SubsonicUrl(), cfg.SubsonicParams(), cfg.UserAgent())
	if ctx.Err() != nil {
		return
	}
	l := logger.FromContext(ctx)
	if err != nil {
		// TestSubsonic returns sanitized errors, without the request URL or response body.
		l.Warn().Err(err).Msg("Engine: Subsonic connection check failed; TuneTrail continues serving")
		return
	}
	l.Info().Msg("Engine: Subsonic connection validated successfully")
}

// RunImporter imports the files waiting in the import folder of each profile. imports carries the
// import settings and the image cache that receives the covers of a package (#158).
func RunImporter(l *zerolog.Logger, store db.DB, mbzc mbz.MusicBrainzCaller, imports *importer.Importer) (packagePending bool) {
	profiles, err := store.ListListeningProfiles(logger.NewContext(l))
	if err != nil {
		l.Error().Err(err).Msg("Importer: cannot list profiles")
		return false
	}
	for _, profile := range profiles {
		folder := path.Join(imports.ConfigDir, "import", fmt.Sprint(profile.ID))
		info, err := os.Lstat(folder)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() {
			l.Warn().Msg("Importer: profile directory missing or symlinked")
			continue
		}
		files, err := os.ReadDir(folder)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			l.Error().Err(err).Msg("Importer: cannot read profile import directory")
			continue
		}
		ctx := importer.WithFolderImport(logger.WithProfile(db.WithProfile(logger.NewContext(l), profile.ID), profile.Slug))
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			filename := path.Join(fmt.Sprint(profile.ID), file.Name())
			if _, err := importProfileFile(ctx, store, mbzc, imports, filename); err != nil {
				l.Error().Err(err).Msg("Importer: profile import failed")
				// A file with no admissible row would fail on every boot: set it aside (ISSUE-297).
				if errors.Is(err, importer.ErrNothingAdmitted) {
					if qerr := quarantineImportFile(imports.ConfigDir, path.Join(imports.ConfigDir, "import", filename), profile.ID, file.Name()); qerr != nil {
						l.Error().Err(qerr).Msg("Importer: could not move the refused file to import_failed")
					}
				}
				packagePending = packagePending || errors.Is(err, importer.ErrPackageIncomplete)
			}
		}
	}
	return packagePending
}
