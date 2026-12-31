package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/idle"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

var _ ingestWorkSchedule = (*sqlite.Sqlite)(nil)

type ingestTestStep func(context.Context) (bool, error)

func (step ingestTestStep) ResolveNextIngest(ctx context.Context, _ mbz.MusicBrainzCaller) (bool, error) {
	return step(ctx)
}

type ingestTestSchedule struct {
	ingestTestStep
	wake chan struct{}
	next func() (time.Time, error)
}

func (s ingestTestSchedule) IngestWake() <-chan struct{} { return s.wake }

func (s ingestTestSchedule) NextIngestWork(context.Context) (time.Time, error) { return s.next() }

func TestIngestRecoverySleepsAfterOwnWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		var steps, schedules atomic.Int32
		store := ingestTestSchedule{wake: wake, ingestTestStep: func(context.Context) (bool, error) {
			if steps.Add(1) == 1 {
				wake <- struct{}{} // Claim and decision writes are coalesced.
				return true, nil
			}
			return false, nil
		}, next: func() (time.Time, error) {
			schedules.Add(1)
			return time.Time{}, nil
		}}
		done := startIngestRecovery(ctx, store, nil)
		time.Sleep(ingestWriterGap + idle.Max - time.Millisecond)
		synctest.Wait()
		require.EqualValues(t, 2, steps.Load())
		require.EqualValues(t, 1, schedules.Load())
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		require.EqualValues(t, 3, steps.Load(), "the ceiling still covers external SQLite writers")
		cancel()
		<-done
	})
}

func TestIngestRecoveryKeepsWakeBetweenLookupAndWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		steps, ready := 0, false
		store := ingestTestSchedule{wake: wake, ingestTestStep: func(context.Context) (bool, error) {
			steps++
			found := ready
			ready = false
			return found, nil
		}, next: func() (time.Time, error) {
			if steps == 1 {
				// The lookup saw an empty queue just before another connection committed.
				ready = true
				wake <- struct{}{}
			}
			return time.Time{}, nil
		}}
		done := startIngestRecovery(ctx, store, nil)
		synctest.Wait()
		require.Equal(t, 2, steps, "the buffered commit starts a claim without advancing the clock")
		require.False(t, ready)
		cancel()
		<-done
	})
}

func TestIngestRecoveryBacksOffWithPendingWake(t *testing.T) {
	for _, failClaim := range []bool{true, false} {
		name := "failed schedule"
		if failClaim {
			name = "failed claim"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				wake := make(chan struct{}, 1)
				failure := errors.New("store unavailable")
				steps := 0
				store := ingestTestSchedule{wake: wake, ingestTestStep: func(context.Context) (bool, error) {
					steps++
					if failClaim {
						select {
						case wake <- struct{}{}:
						default:
						}
						return false, failure
					}
					return false, nil
				}, next: func() (time.Time, error) {
					wake <- struct{}{}
					return time.Time{}, failure
				}}
				done := startIngestRecovery(ctx, store, nil)
				time.Sleep(3*ingestRetryPause - time.Millisecond)
				synctest.Wait()
				require.Equal(t, 3, steps)
				cancel()
				<-done
			})
		})
	}
}

func TestIngestRecoveryUsesTimers(t *testing.T) {
	for _, kind := range []string{"scheduled", "without tracker", "resolver only"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				delay := 2500 * time.Millisecond
				start := time.Now()
				due := start.Add(delay)
				var claims []time.Duration
				step := ingestTestStep(func(context.Context) (bool, error) {
					claims = append(claims, time.Since(start))
					return false, nil
				})
				s := ingestTestSchedule{ingestTestStep: step, next: func() (time.Time, error) {
					if time.Now().Before(due) {
						return due, nil
					}
					return time.Time{}, nil
				}}
				var store ingestResolver = s
				switch kind {
				case "scheduled":
					s.wake = make(chan struct{}, 1)
					store = s
				case "resolver only":
					store = step
				}
				done := startIngestRecovery(ctx, store, nil)
				time.Sleep(delay + time.Millisecond)
				synctest.Wait()
				switch kind {
				case "scheduled":
					require.Equal(t, []time.Duration{0, delay}, claims)
				case "without tracker":
					require.Equal(t, []time.Duration{0, time.Second, 2 * time.Second, delay}, claims)
				case "resolver only":
					require.Equal(t, []time.Duration{0, time.Second, 2 * time.Second}, claims)
				}
				cancel()
				<-done
			})
		})
	}
}

func TestIngestRecoveryYieldsAndStopsDuringBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var steps atomic.Int32
		start := time.Now()
		step := ingestTestStep(func(context.Context) (bool, error) {
			steps.Add(1)
			return true, nil
		})
		done := startIngestRecovery(ctx, step, nil)
		// A competing writer can run between the first and second receipt.
		time.Sleep(ingestWriterGap / 2)
		synctest.Wait()
		require.EqualValues(t, 1, steps.Load())
		time.Sleep(49 * ingestWriterGap)
		synctest.Wait()
		require.EqualValues(t, 50, steps.Load(), "a backlog continues beyond the old 32-receipt burst")
		stopping := time.Since(start)
		cancel()
		<-done
		require.Equal(t, stopping, time.Since(start))
		require.EqualValues(t, 50, steps.Load())
	})
}
