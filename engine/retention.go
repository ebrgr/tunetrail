package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/logger"
)

const (
	retentionStartupDelay = 30 * time.Second
	retentionInterval     = 24 * time.Hour
	retentionWriterGap    = 25 * time.Millisecond
	retentionBatchSize    = 100
	// Give each removal its own budget so a large backlog cannot starve the other.
	retentionBatchBudget = 100
)

type retentionStore interface {
	DeleteExpiredSessions(context.Context, time.Time, int) (int64, error)
	PurgeClosedIngestDetails(context.Context, time.Time, int) (int64, error)
}

// startRetention schedules one pass at a time and lets the engine join it on shutdown.
func startRetention(ctx context.Context, store any) <-chan struct{} {
	done := make(chan struct{})
	retention, ok := store.(retentionStore)
	if !ok {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		timer := time.NewTimer(retentionStartupDelay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}

			sessionsErr := drainRetentionBatches(ctx, retention.DeleteExpiredSessions)
			receiptsErr := drainRetentionBatches(ctx, retention.PurgeClosedIngestDetails)
			if sessionsErr != nil || receiptsErr != nil {
				event := logger.FromContext(ctx).Warn()
				if sessionsErr != nil {
					event.Str("sessions_error", retentionErrorReason(sessionsErr))
				}
				if receiptsErr != nil {
					event.Str("receipt_variants_error", retentionErrorReason(receiptsErr))
				}
				event.Msg("Daily retention failed")
			}
			// Start the next interval after this pass, including on failure or after sleep.
			timer.Reset(retentionInterval)
		}
	}()
	return done
}

// drainRetentionBatches stops on a partial batch or when the daily budget is spent.
// Yield the write lock after every nonempty batch, including before the other removal.
func drainRetentionBatches(ctx context.Context, remove func(context.Context, time.Time, int) (int64, error)) error {
	for range retentionBatchBudget {
		if ctx.Err() != nil {
			return nil
		}
		count, err := remove(ctx, time.Now(), retentionBatchSize)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if count > 0 && !idle.Wait(ctx, nil, retentionWriterGap, retentionWriterGap) {
			return nil
		}
		if count < retentionBatchSize {
			return nil
		}
	}
	return nil
}

// retentionErrorReason keeps database error text out of the log because it can contain row data.
func retentionErrorReason(err error) string {
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		return fmt.Sprintf("SQLite error %d", coded.Code())
	}
	return fmt.Sprintf("database operation failed (%T)", err)
}
