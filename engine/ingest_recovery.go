package engine

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

type ingestResolver interface {
	ResolveNextIngest(context.Context, mbz.MusicBrainzCaller) (bool, error)
}

// defaultIngestRecoveryInterval is how long the server waits between bursts of resolution.
const defaultIngestRecoveryInterval = time.Second

// ingestRecoveryInterval differs from the default only in this package's tests, which would
// otherwise spend most of a second idle after each submission.
var ingestRecoveryInterval = defaultIngestRecoveryInterval

// startIngestRecovery drains bounded bursts and lets the engine join it on shutdown.
func startIngestRecovery(ctx context.Context, store any, mbzc mbz.MusicBrainzCaller) <-chan struct{} {
	done := make(chan struct{})
	resolver, ok := store.(ingestResolver)
	if !ok {
		close(done)
		return done
	}
	// Attribute both receipt SQL and the existing retry tick to this worker.
	ctx = logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.ReceiptRecovery })
	go func() {
		defer close(done)
		timer := time.NewTicker(ingestRecoveryInterval)
		defer timer.Stop()
		for ctx.Err() == nil {
			for attempt := 0; attempt < 32 && ctx.Err() == nil; attempt++ {
				found, err := resolver.ResolveNextIngest(ctx, mbzc)
				logger.Step(ctx, found)
				if err != nil {
					if ctx.Err() == nil {
						logger.FromContext(ctx).Warn().Msg("Active ingest resolution failed; receipt remains durable")
					}
					break
				}
				if !found {
					break
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				logger.Wake(ctx, false, false)
			}
		}
	}()
	return done
}

// Leave time for catalog and ingest work between full passes, even during continuous enrichment.
const pendingIdentityRecoveryInterval = 5 * time.Second

type pendingIdentityResolver interface {
	PendingIdentityWake() <-chan struct{}
	RecheckPendingIdentity(context.Context, mbz.MusicBrainzCaller) error
}

// startPendingIdentityRecovery runs one startup pass, then waits for a catalog change.
// It is separate from new receipts so its MusicBrainz lookups run outside their worker.
func startPendingIdentityRecovery(ctx context.Context, store any, mbzc mbz.MusicBrainzCaller, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	resolver, ok := store.(pendingIdentityResolver)
	if !ok {
		close(done)
		return done
	}
	ctx = logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.ReceiptRecovery })
	go func() {
		defer close(done)
		wake := resolver.PendingIdentityWake()
		timer := time.NewTimer(interval)
		defer timer.Stop()
		// The startup pass already includes catalog changes made before this worker started.
		select {
		case <-wake:
		default:
		}
		for ctx.Err() == nil {
			if err := resolver.RecheckPendingIdentity(ctx, mbzc); err != nil && ctx.Err() == nil {
				logger.FromContext(ctx).Warn().Err(err).Msg("Pending identity recheck failed")
			}
			// Keep the wake buffered during the interval. The next pass then settles all
			// catalog commits so far, including the last one in a burst.
			timer.Reset(interval)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
		}
	}()
	return done
}
