// Package relayoutbox runs bounded delivery attempts for an already durable store.
package relayoutbox

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/relay"
)

// Store exposes only transactional claims and sanitized delivery state.
type Store interface {
	// RelayWake receives when relay work or its configuration may have changed.
	RelayWake() <-chan struct{}
	// NextRelayWork returns when the earliest item can be claimed, or zero when nothing is scheduled.
	NextRelayWork(context.Context) (time.Time, error)
	ClaimRelayBatch(context.Context, time.Time) (relay.Batch, error)
	RelayTarget(context.Context, relay.Batch) (string, string, relay.NetworkPolicy, error)
	RelayPayload(context.Context, relay.Batch, relay.Item) ([]byte, error)
	FailRelaySource(context.Context, relay.Batch, relay.Item, error) error
	RenewRelayBatch(context.Context, relay.Batch, time.Time, ...relay.Item) (bool, error)
	FinishRelayBatch(context.Context, relay.Batch, []relay.Item, relay.Result, time.Time, bool) (bool, error)
	RelayProfiles(context.Context) ([]int32, error)
	ExpireRelayWork(context.Context, int32, time.Time) (int64, error)
}

const (
	// probeGap spaces the looks of one worker, because its own writes also raise wakes.
	probeGap = 250 * time.Millisecond
	// failurePause follows a failed or unproductive claim, including SQLite contention.
	failurePause = time.Second
)

// Run starts bounded concurrent workers. userAgent identifies the server in each delivery (#163). Stop claims before canceling attempts.
func Run(ctx, claims context.Context, store Store, userAgent string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				work(ctx, claims, store, userAgent, time.Now)
			})
		}
		workers.Go(func() {
			// Maintenance is independent of claims and keeps its own periodic counters.
			claims := logger.WithWorker(claims, func(w *logger.Workers) *logger.Worker { return &w.OutboxMaintenance })
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				select {
				case <-claims.Done():
					return
				case <-ctx.Done():
					return
				case now := <-tick.C:
					logger.Wake(claims, false, false)
					profiles, err := store.RelayProfiles(claims)
					found := false
					if err != nil {
						logger.Step(claims, false)
						continue
					}
					for _, profile := range profiles {
						if claims.Err() != nil {
							return
						}
						expired, err := store.ExpireRelayWork(claims, profile, now) // Retry errors on the next maintenance tick.
						found = found || err == nil && expired > 0
					}
					logger.Step(claims, found)
				}
			}
		})
		workers.Wait()
	}()
	return done
}

// work claims only when an item is due and otherwise sleeps until a wake or the next known due time
// (ISSUE-400). It continues at once after progress and pauses after a failed or unproductive claim.
func work(ctx, claims context.Context, store Store, userAgent string, now func() time.Time) {
	// Count claims and delivery with the same counter, keeping their separate cancellation.
	selectWorker := func(w *logger.Workers) *logger.Worker { return &w.Outbox }
	ctx = logger.WithWorker(ctx, selectWorker)
	claims = logger.WithWorker(claims, selectWorker)
	// Either context ends the wait.
	waiting, cancel := context.WithCancel(claims)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	for waiting.Err() == nil {
		gap, delay := failurePause, failurePause
		next, err := store.NextRelayWork(claims)
		found := false
		switch {
		case err != nil: // The wake was already taken, so look again soon.
		case next.IsZero() || next.After(now()):
			gap, delay = probeGap, idle.Until(next, now())
		default:
			batch, err := store.ClaimRelayBatch(claims, now())
			found = err == nil && len(batch.Items) > 0
			if found && process(ctx, store, userAgent, batch, now) {
				logger.Step(claims, true)
				continue
			}
		}
		logger.Step(claims, found)
		if !idle.Wait(waiting, store.RelayWake(), gap, delay) {
			return
		}
	}
}

// process persists each sub-lot before starting another POST and always releases the claim.
func process(ctx context.Context, store Store, userAgent string, batch relay.Batch, now func() time.Time) (progress bool) {
	defer func() {
		// A failed final write leaves the lease available for crash recovery.
		_, _ = store.FinishRelayBatch(ctx, batch, nil, relay.Result{}, now(), true)
	}()
	if ctx.Err() != nil {
		return
	}
	base, token, permissions, err := store.RelayTarget(ctx, batch)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, relay.ErrConfigInvalid) {
			diagnostic := relay.Describe(base, "config_invalid", "")
			if validation, ok := errors.AsType[*relay.ValidationError](err); ok {
				diagnostic = validation.Diagnostic
			}
			relay.LogDiagnostic(ctx, batch.Profile, diagnostic, now())
			_, _ = store.FinishRelayBatch(ctx, batch, nil, relay.Result{Class: relay.ConfigInvalid, Diagnostic: diagnostic}, now(), true) // Lease recovery covers a failed write.
		}
		return false
	}
	sender := relay.NewDeliverer(userAgent, permissions, now)
	queue := [][]relay.Item{batch.Items}
	for posts := 0; len(queue) > 0 && posts < batch.PostBudget && ctx.Err() == nil; {
		part := queue[0]
		queue = queue[1:]
		items := make([]relay.Item, 0, len(part))
		payload := make([][]byte, 0, len(part))
		for _, item := range part {
			raw, err := store.RelayPayload(ctx, batch, item)
			if errors.Is(err, db.ErrNotFound) || errors.Is(err, relay.ErrSourceInvalid) {
				if err := store.FailRelaySource(ctx, batch, item, err); err != nil {
					return
				}
				progress = true
				continue
			}
			if err != nil {
				return
			}
			items = append(items, item)
			payload = append(payload, raw)
		}
		if len(items) == 0 {
			continue
		}
		kind := "single"
		if len(items) > 1 {
			kind = "import"
		}
		// Preserve the versioned bytes for each item across envelope compositions.
		body := append([]byte(`{"listen_type":"`+kind+`","payload":[`), bytes.Join(payload, []byte(","))...)
		body = append(body, ']', '}')
		renewed, err := store.RenewRelayBatch(ctx, batch, now(), items...)
		if err != nil || !renewed {
			return
		}
		posts++
		result := sender.Deliver(ctx, base+"/submit-listens", token, body)
		if result.Class != relay.Success && ctx.Err() != nil {
			return
		}
		diagnostic := result.Diagnostic
		if diagnostic.Code == "" && (result.RemainingZero || (result.Class != relay.Success && result.Class != relay.BadRequest)) {
			diagnostic = relay.Describe(base, "destination_paused", "")
		}
		if result.Class == relay.Success && result.RemainingZero {
			relay.LogPreventivePause(ctx, batch.Profile, diagnostic, now())
		} else {
			relay.LogDiagnostic(ctx, batch.Profile, diagnostic, now())
		}
		if result.Class == relay.Success {
			result.Diagnostic = relay.Describe(base, "", "")
		}
		settled, err := finishAttempt(ctx, store, batch, items, result, now())
		if err != nil || !settled {
			return
		}
		progress = true
		if result.RemainingZero {
			return
		}
		switch result.Class {
		case relay.Success:
		case relay.BadRequest:
			if len(items) > 1 {
				middle := len(items) / 2
				queue = append([][]relay.Item{items[:middle], items[middle:]}, queue...)
			}
		default:
			return
		}
	}
	return progress
}

// Record an acknowledged response even when shutdown canceled the request context.
func finishAttempt(ctx context.Context, store Store, batch relay.Batch, items []relay.Item, result relay.Result, at time.Time) (bool, error) {
	if result.Class == relay.Success {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	return store.FinishRelayBatch(ctx, batch, items, result, at, false)
}
