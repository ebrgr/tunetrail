package engine

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

type ingestResolver interface {
	ResolveNextIngest(context.Context, mbz.MusicBrainzCaller) (bool, error)
}

type ingestWorkSchedule interface {
	IngestWake() <-chan struct{}
	// NextIngestWork includes commits represented by wakes already consumed.
	NextIngestWork(context.Context) (time.Time, error)
}

const (
	// Give other SQLite writers a chance to acquire the lock between receipts.
	ingestWriterGap = 2 * time.Millisecond
	// Failed operations and stores without commit wakes keep the old retry cadence.
	ingestRetryPause = time.Second
)

// startIngestRecovery drains due receipts and lets the engine join it on shutdown.
func startIngestRecovery(ctx context.Context, store any, mbzc mbz.MusicBrainzCaller) <-chan struct{} {
	done := make(chan struct{})
	resolver, ok := store.(ingestResolver)
	if !ok {
		close(done)
		return done
	}
	schedule, _ := store.(ingestWorkSchedule)
	ctx = logger.WithWorker(ctx, func(w *logger.Workers) *logger.Worker { return &w.ReceiptRecovery })
	go func() {
		defer close(done)
		runIngestRecovery(ctx, resolver, schedule, mbzc)
	}()
	return done
}

// runIngestRecovery yields after progress, backs off on errors and sleeps on the commit signal
// or the next due time after an empty claim.
func runIngestRecovery(ctx context.Context, resolver ingestResolver, schedule ingestWorkSchedule, mbzc mbz.MusicBrainzCaller) {
	var wake <-chan struct{}
	if schedule != nil {
		wake = schedule.IngestWake()
	}
	timer := time.NewTimer(ingestWriterGap)
	timer.Stop()
	defer timer.Stop()
	for ctx.Err() == nil {
		found, err := resolver.ResolveNextIngest(ctx, mbzc)
		logger.Step(ctx, found)
		if err == nil && found {
			// Pacing an active drain is separate from waking a sleeping queue.
			timer.Reset(ingestWriterGap)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			continue
		}

		delay := ingestRetryPause
		waitWake := wake
		if err == nil && schedule != nil {
			// Consume pending writes before the settled read. Clearing the channel after
			// that read could drop a commit made just as we go to sleep.
			select {
			case <-wake:
			default:
			}
			var due time.Time
			due, err = schedule.NextIngestWork(ctx)
			if err == nil {
				delay = idle.Until(due, time.Now())
				if wake == nil {
					delay = min(delay, ingestRetryPause)
				}
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				logger.FromContext(ctx).Warn().Msg("Active ingest resolution failed; receipt remains durable")
			}
			// Commits, including our own, cannot shorten error backoff.
			waitWake = nil
		}
		if !idle.Wait(ctx, waitWake, 0, delay) {
			return
		}
	}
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
