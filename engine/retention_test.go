package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ retentionStore = (*sqlite.Sqlite)(nil)

type retentionTestStore struct {
	sessions, receipts func(context.Context, time.Time, int) (int64, error)
}

func (s retentionTestStore) DeleteExpiredSessions(ctx context.Context, now time.Time, limit int) (int64, error) {
	return s.sessions(ctx, now, limit)
}

func (s retentionTestStore) PurgeClosedIngestDetails(ctx context.Context, now time.Time, limit int) (int64, error) {
	return s.receipts(ctx, now, limit)
}

// TestRetentionSchedule verifies that idle passes make two calls and missed intervals do not pile up.
func TestRetentionSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var sessions, receipts atomic.Int32
		store := retentionTestStore{
			sessions: func(context.Context, time.Time, int) (int64, error) {
				if sessions.Add(1) == 2 {
					// Model a pass that outlasts several intervals.
					time.Sleep(3 * retentionInterval)
				}
				return 0, nil
			},
			receipts: func(context.Context, time.Time, int) (int64, error) {
				receipts.Add(1)
				return 0, nil
			},
		}
		done := startRetention(ctx, store)
		time.Sleep(retentionStartupDelay - time.Second)
		synctest.Wait()
		require.Zero(t, sessions.Load())
		require.Zero(t, receipts.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, sessions.Load())
		require.EqualValues(t, 1, receipts.Load())

		time.Sleep(retentionInterval - time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, sessions.Load())
		require.EqualValues(t, 1, receipts.Load())
		time.Sleep(time.Second + 3*retentionInterval)
		synctest.Wait()
		require.EqualValues(t, 2, sessions.Load())
		require.EqualValues(t, 2, receipts.Load())

		time.Sleep(retentionInterval - time.Second)
		synctest.Wait()
		require.EqualValues(t, 2, sessions.Load())
		require.EqualValues(t, 2, receipts.Load())
		cancel()
		<-done
	})
}

// TestRetentionBatchBudget verifies pacing and independent budgets even when both queues stay full.
func TestRetentionBatchBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var sessions, receipts atomic.Int32
		var previous time.Time
		full := func(calls *atomic.Int32) func(context.Context, time.Time, int) (int64, error) {
			return func(_ context.Context, now time.Time, limit int) (int64, error) {
				assert.Equal(t, retentionBatchSize, limit)
				if !previous.IsZero() {
					assert.GreaterOrEqual(t, now.Sub(previous), retentionWriterGap)
				}
				previous = now
				calls.Add(1)
				return int64(limit), nil
			}
		}
		done := startRetention(ctx, retentionTestStore{sessions: full(&sessions), receipts: full(&receipts)})
		time.Sleep(retentionStartupDelay + 2*retentionBatchBudget*retentionWriterGap)
		synctest.Wait()
		require.EqualValues(t, retentionBatchBudget, sessions.Load())
		require.EqualValues(t, retentionBatchBudget, receipts.Load())
		time.Sleep(time.Hour)
		synctest.Wait()
		require.EqualValues(t, retentionBatchBudget, sessions.Load())
		require.EqualValues(t, retentionBatchBudget, receipts.Load())
		cancel()
		<-done
	})
}

// TestRetentionPartialBatch verifies that a nonempty partial batch finishes a drain.
func TestRetentionPartialBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		err := drainRetentionBatches(t.Context(), func(_ context.Context, _ time.Time, limit int) (int64, error) {
			calls++
			if calls == 1 {
				return int64(limit), nil
			}
			return 1, nil
		})
		require.NoError(t, err)
		require.Equal(t, 2, calls)
	})
}

// TestRetentionShutdown checks both cancellation in a batch and interruption of the inter-batch pause.
func TestRetentionShutdown(t *testing.T) {
	for _, duringQuery := range []bool{true, false} {
		name := "between batches"
		if duringQuery {
			name = "during query"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var sessions, receipts atomic.Int32
				done := startRetention(ctx, retentionTestStore{
					sessions: func(ctx context.Context, _ time.Time, limit int) (int64, error) {
						sessions.Add(1)
						if duringQuery {
							<-ctx.Done()
							return 0, ctx.Err()
						}
						return int64(limit), nil
					},
					receipts: func(context.Context, time.Time, int) (int64, error) {
						receipts.Add(1)
						return 0, nil
					},
				})
				time.Sleep(retentionStartupDelay)
				synctest.Wait()
				before := time.Now()
				cancel()
				<-done
				require.Equal(t, before, time.Now())
				require.EqualValues(t, 1, sessions.Load())
				require.Zero(t, receipts.Load())
			})
		})
	}
}

type retentionTestLog chan string

func (out retentionTestLog) Write(p []byte) (int, error) {
	out <- string(p)
	return len(p), nil
}

// TestRetentionErrors verifies one sanitized event per failed pass and the normal retry interval.
func TestRetentionErrors(t *testing.T) {
	for _, failReceipts := range []bool{false, true} {
		name := "sessions"
		if failReceipts {
			name = "both removals"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				output := make(retentionTestLog, 8)
				log := zerolog.New(output)
				ctx, cancel := context.WithCancel(logger.NewContext(&log))
				defer cancel()
				var sessions, receipts atomic.Int32
				store := retentionTestStore{
					sessions: func(context.Context, time.Time, int) (int64, error) {
						sessions.Add(1)
						return 0, errors.New("session-private-id")
					},
					receipts: func(context.Context, time.Time, int) (int64, error) {
						receipts.Add(1)
						if failReceipts {
							return 0, errors.New("private-listening-data")
						}
						return 0, nil
					},
				}
				done := startRetention(ctx, store)
				time.Sleep(retentionStartupDelay + retentionInterval - time.Second)
				synctest.Wait()
				require.EqualValues(t, 1, sessions.Load())
				require.EqualValues(t, 1, receipts.Load())
				require.Len(t, output, 1)
				line := <-output
				require.Contains(t, line, "sessions_error")
				if failReceipts {
					require.Contains(t, line, "receipt_variants_error")
				}
				require.NotContains(t, line, "session-private-id")
				require.NotContains(t, line, "private-listening-data")

				time.Sleep(time.Second)
				synctest.Wait()
				require.EqualValues(t, 2, sessions.Load())
				require.EqualValues(t, 2, receipts.Load())
				require.Len(t, output, 1)
				cancel()
				<-done
			})
		})
	}
}
