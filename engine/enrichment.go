package engine

import (
	"context"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

type enrichmentResolver interface {
	ConfigureEnrichmentProviders(context.Context, *enrichment.Registry) error
	ResolveNextEnrichmentChain(context.Context, *enrichment.Registry) (bool, error)
}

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
	if startup, ok := store.(interface {
		ConfigureEnrichmentProvidersWithSettings(context.Context, *enrichment.Registry, []cfg.EnrichmentProviderSetting) error
	}); ok {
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
	if history, ok := store.(interface {
		QueueHistoricalEnrichment(context.Context) (bool, error)
		ResolveNextHistoricalEnrichmentChain(context.Context, *enrichment.Registry) (bool, error)
	}); ok {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			// Reporting no progress keeps the historical pass paced by the ticker after every chain.
			runEnrichmentLoop(ctx, func(ctx context.Context) (bool, error) {
				found, err := history.ResolveNextHistoricalEnrichmentChain(ctx, registry)
				if err == nil && !found {
					_, err = history.QueueHistoricalEnrichment(ctx)
				}
				return false, err
			}, "Historical enrichment could not be stored", ticker.C)
		}()
	}
	go func() { workers.Wait(); close(done) }()
	go func() {
		defer workers.Done()
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		runEnrichmentLoop(ctx, func(ctx context.Context) (bool, error) {
			return resolver.ResolveNextEnrichmentChain(ctx, registry)
		}, "Enrichment work could not be stored", timer.C)
	}()
	return done
}

// runEnrichmentLoop repeats step until ctx ends. It moves on at once after progress and otherwise
// waits for the next tick, so a failure or an empty queue never spins. ISSUE-086: the ticks are
// injected so tests drive the loop without real time.
func runEnrichmentLoop(ctx context.Context, step func(context.Context) (bool, error), warning string, ticks <-chan time.Time) {
	for ctx.Err() == nil {
		found, err := step(ctx)
		if err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn().Msg(warning)
		}
		if err == nil && found {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
