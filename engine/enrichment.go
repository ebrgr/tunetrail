package engine

import (
	"context"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

type enrichmentResolver interface {
	ConfigureEnrichmentProviders(context.Context, *enrichment.Registry) error
	ResolveNextEnrichmentChain(context.Context, *enrichment.Registry) (bool, error)
	// EnrichmentWake receives when work may have been queued for the live or the history worker.
	EnrichmentWake(historical bool) <-chan struct{}
	// NextEnrichmentWork returns the first retry or lease expiry after the given time, or zero.
	NextEnrichmentWork(ctx context.Context, after time.Time) (time.Time, error)
}

// enrichmentStartupStore applies the saved source settings together with the registry. A store
// without it keeps the choices of the registry.
type enrichmentStartupStore interface {
	ConfigureEnrichmentProvidersWithSettings(context.Context, *enrichment.Registry, []cfg.EnrichmentProviderSetting) error
}

type enrichmentHistorian interface {
	HistoricalEnrichmentChanged(context.Context) bool
	NextHistoricalEnrichmentWork(context.Context, time.Time) (time.Time, error)
	StepHistoricalEnrichment(context.Context, *enrichment.Registry) (bool, error)
}

// enrichmentPause spaces the steps of the history worker and the looks of an idle or failing one.
const enrichmentPause = time.Second

// enrichmentRegistry lists every source this process knows. A source that is not configured is
// registered as unavailable, so the stored registry still lists it; the effective configuration
// determines its enabled flag and order (ISSUE-220).
func enrichmentRegistry(ctx context.Context, mbzc mbz.MusicBrainzCaller) *enrichment.Registry {
	registry := enrichment.NewRegistry()
	values := cfg.StartupManagedSettings()
	var subsonic enrichment.Provider
	if cfg.SubsonicEnabled() {
		client, err := enrichment.NewSubsonic(cfg.SubsonicUrl(), cfg.SubsonicParams(), cfg.UserAgent(), time.Duration(enrichmentNumber(values, "NAVIDROME_TIMEOUT", 5))*time.Second, enrichmentInterval(values, "NAVIDROME", time.Second/time.Duration(enrichmentNumber(values, "NAVIDROME_RATE", 1))))
		if err == nil {
			subsonic = client
		} else {
			logger.FromContext(ctx).Warn().Msg("Subsonic enrichment configuration unavailable")
		}
	}
	// The descriptors are constants and valid, so registration cannot fail.
	_ = registry.Register(enrichtypes.SubsonicDescriptor, subsonic)
	// Relay approval is per receipt and may change without restarting the engine.
	lb := enrichment.NewListenBrainz(cfg.UserAgent(), nil)
	lb.SetLimits(time.Duration(enrichmentNumber(values, "LISTENBRAINZ_TIMEOUT", 5))*time.Second, enrichmentInterval(values, "LISTENBRAINZ", time.Second/time.Duration(enrichmentNumber(values, "LISTENBRAINZ_RATE", 1))))
	_ = registry.Register(enrichtypes.ListenBrainzDescriptor, enrichment.NewListenBrainzProvider(lb))
	// The resolver and every MusicBrainz provider draw from the one queue of the real client.
	if budget, ok := mbzc.(enrichment.Budget); ok {
		registry.SetBudget(enrichment.BudgetMusicBrainz, musicBrainzEnrichmentBudget(values, budget))
	}
	// A missing budget leaves the provider visible but unavailable.
	mb := musicBrainzProvider(ctx, cfg.MusicBrainzUrl(), registry)
	if mb != nil {
		mb = enrichmentTimeout{Provider: mb, timeout: time.Duration(enrichmentNumber(values, "MUSICBRAINZ_TIMEOUT", 20)) * time.Second}
	}
	_ = registry.Register(enrichtypes.MusicBrainzDescriptor, mb)
	return registry
}

// musicBrainzConfigWarning is logged when the configured endpoint is rejected. The message is a
// fixed constant: it never echoes the URL because the configuration may embed a credential.
const musicBrainzConfigWarning = "MusicBrainz enrichment configuration unavailable: the URL must be http or https without embedded credentials, query or fragment"

// musicBrainzProvider builds the MusicBrainz provider when the configured endpoint is valid. An
// invalid endpoint disables the source and logs a clear warning (ISSUE-226).
func musicBrainzProvider(ctx context.Context, endpoint string, registry *enrichment.Registry) enrichment.Provider {
	budget, ok := registry.Budget(enrichment.BudgetMusicBrainz)
	if !ok {
		return nil
	}
	client, err := enrichment.NewMusicBrainz(endpoint, cfg.UserAgent(), budget)
	if err == nil {
		return client
	}
	logger.FromContext(ctx).Warn().Msg(musicBrainzConfigWarning)
	return nil
}

// startEnrichment owns a separate worker so external calls never delay admission or receipt recovery.
func startEnrichment(ctx context.Context, store any, mbzc mbz.MusicBrainzCaller) <-chan struct{} {
	done := make(chan struct{})
	resolver, ok := store.(enrichmentResolver)
	if !ok {
		close(done)
		return done
	}
	registry := enrichmentRegistry(ctx, mbzc)
	// Reconcile choices and availability in one startup transaction before processing jobs.
	var err error
	if startup, ok := store.(enrichmentStartupStore); ok {
		err = startup.ConfigureEnrichmentProvidersWithSettings(ctx, registry, cfg.EnrichmentSettings(cfg.StartupManagedSettings()))
	} else {
		err = resolver.ConfigureEnrichmentProviders(ctx, registry)
	}
	if err != nil {
		logger.FromContext(ctx).Warn().Msg("Enrichment queue configuration unavailable")
		close(done)
		return done
	}
	var workers sync.WaitGroup
	workers.Add(1)
	if history, ok := store.(enrichmentHistorian); ok {
		workers.Go(func() {
			// The historical pass keeps its pace of one step per pause while it has work.
			historyCtx := logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.HistoricalEnrichment })
			runEnrichmentLoop(historyCtx, func(ctx context.Context) (bool, error) {
				return history.StepHistoricalEnrichment(ctx, registry)
			}, "Historical enrichment could not be stored", enrichmentPause, resolver.EnrichmentWake(true), history.NextHistoricalEnrichmentWork, history.HistoricalEnrichmentChanged)
		})
	}
	go func() { workers.Wait(); close(done) }()
	go func() {
		defer workers.Done()
		liveCtx := logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.LiveEnrichment })
		runEnrichmentLoop(liveCtx, func(ctx context.Context) (bool, error) {
			return resolver.ResolveNextEnrichmentChain(ctx, registry)
		}, "Enrichment work could not be stored", 0, resolver.EnrichmentWake(false), resolver.NextEnrichmentWork, nil)
	}()
	return done
}

// runEnrichmentLoop repeats step until ctx ends. After progress it waits only for pace; after a
// failure it pauses briefly. With nothing to do it sleeps until a wake or the next retry or lease
// expiry, instead of polling the queue every second (ISSUE-400).
func runEnrichmentLoop(ctx context.Context, step func(context.Context) (bool, error), warning string, pace time.Duration,
	wake <-chan struct{}, next func(context.Context, time.Time) (time.Time, error), changed func(context.Context) bool) {
	for ctx.Err() == nil {
		started := time.Now()
		found, err := step(ctx)
		logger.Step(ctx, found)
		if err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn().Msg(warning)
		}
		gap, delay := enrichmentPause, enrichmentPause
		if err == nil && found {
			if pace == 0 {
				continue
			}
			gap, delay = pace, pace
		} else if err == nil {
			// A failed read keeps the short pause: the wake that started this step is already spent.
			if due, err := next(ctx, started); err == nil {
				delay = idle.Until(due, time.Now())
				if changed != nil {
					if !waitForHistory(ctx, wake, delay, changed) {
						return
					}
					continue
				}
			}
		}
		if !idle.Wait(ctx, wake, gap, delay) {
			return
		}
	}
}

// waitForHistory keeps the original deadline across live-only wakes. Only a successful
// empty step can enter this wait. Progress, errors and restart always run another step.
func waitForHistory(ctx context.Context, wake <-chan struct{}, delay time.Duration, changed func(context.Context) bool) bool {
	// Classify the eventual timer by the original wait even after an irrelevant wake.
	ceiling := delay == idle.Max
	deadline := time.Now().Add(delay)
	gap := enrichmentPause
	for idle.WaitWithCeiling(ctx, wake, gap, delay, ceiling) {
		// A wake racing the timer can also invalidate the empty scan cursor.
		if changed(ctx) || !time.Now().Before(deadline) {
			return true
		}
		delay = time.Until(deadline)
		if delay <= 0 {
			return true
		}
		gap = min(enrichmentPause, delay)
	}
	return false
}
