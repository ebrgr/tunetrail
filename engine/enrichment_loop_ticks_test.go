package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/stretchr/testify/require"
)

// The engine finds these by type assertion, where a changed signature would silently stop a worker.
var (
	_ enrichmentResolver  = (*sqlite.Sqlite)(nil)
	_ enrichmentHistorian = (*sqlite.Sqlite)(nil)
)

type loopOutcome struct {
	found bool
	err   error
}

// loopSteps runs the loop on a fake clock over a plan and returns when each step ran, relative to
// the start. Steps past the plan find nothing.
func loopSteps(t *testing.T, plan []loopOutcome, pace, length time.Duration, wake <-chan struct{}, next func(context.Context, time.Time) (time.Time, error)) []time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), length)
	defer cancel()
	start := time.Now()
	var steps []time.Duration
	runEnrichmentLoop(ctx, func(context.Context) (bool, error) {
		steps = append(steps, time.Since(start))
		if n := len(steps); n <= len(plan) {
			return plan[n-1].found, plan[n-1].err
		}
		return false, nil
	}, "test warning", pace, wake, next, nil)
	return steps
}

func nothingDue(context.Context, time.Time) (time.Time, error) { return time.Time{}, nil }

// TestRunEnrichmentLoop drives the loop on a fake clock: progress continues at once or at the given
// pace, a failure waits briefly and an empty queue sleeps (ISSUE-086, ISSUE-400).
func TestRunEnrichmentLoop(t *testing.T) {
	const s = time.Second
	busy := errors.New("busy")
	for _, tc := range []struct {
		name string
		plan []loopOutcome
		pace time.Duration
		next func(context.Context, time.Time) (time.Time, error)
		want []time.Duration
	}{
		{"progress and failure", []loopOutcome{{true, nil}, {true, nil}, {false, busy}, {true, busy}, {true, nil}}, 0, nothingDue,
			[]time.Duration{0, 0, 0, s, 2 * s, 2 * s, 62 * s, 122 * s}},
		{"history keeps its pace", []loopOutcome{{true, nil}, {true, nil}, {true, nil}}, s, nothingDue,
			[]time.Duration{0, s, 2 * s, 3 * s, 63 * s, 123 * s}},
		{"retry due later", nil, 0, func(_ context.Context, after time.Time) (time.Time, error) {
			if due := time.Unix(946684800+95, 0); due.After(after) { // The fake clock starts in 2000.
				return due, nil
			}
			return time.Time{}, nil
		}, []time.Duration{0, 60 * s, 95 * s}},
		{"failed due time", nil, 0, func(_ context.Context, after time.Time) (time.Time, error) {
			if after.Unix() == 946684800 {
				return time.Time{}, busy
			}
			return time.Time{}, nil
		}, []time.Duration{0, s, 61 * s, 121 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				require.Equal(t, tc.want, loopSteps(t, tc.plan, tc.pace, 125*s, nil, tc.next))
			})
		})
	}
}

// TestRunEnrichmentLoopWakes starts queued work at once and serves a wake raised right after a look
// one pause later, so a burst of commits cannot become a burst of queries.
func TestRunEnrichmentLoopWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wake := make(chan struct{}, 1)
		go func() {
			time.Sleep(10 * time.Second)
			wake <- struct{}{}
			time.Sleep(time.Millisecond)
			wake <- struct{}{}
		}()
		require.Equal(t, []time.Duration{0, 10 * time.Second, 11 * time.Second},
			loopSteps(t, nil, 0, 30*time.Second, wake, nothingDue))
	})
}

// Live wakes keep arriving before and across a retry and a safety wake. A relevant
// commit must still interrupt the wait, and cancellation must end it immediately.
func TestHistoryWakeDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const s = time.Second
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 73*s)
		defer cancel()
		wake := make(chan struct{}, 1)
		go func() {
			for range 72 {
				time.Sleep(s)
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}()
		var steps []time.Duration
		runEnrichmentLoop(ctx, func(context.Context) (bool, error) {
			steps = append(steps, time.Since(start))
			return false, nil
		}, "history", s, wake, func(_ context.Context, after time.Time) (time.Time, error) {
			if after.Equal(start) {
				return start.Add(5500 * time.Millisecond), nil
			}
			return time.Time{}, nil
		}, func(context.Context) bool { return time.Since(start) >= 69*s && len(steps) == 3 })
		require.Equal(t, []time.Duration{0, 5500 * time.Millisecond, 65500 * time.Millisecond, 69500 * time.Millisecond}, steps)
		require.Equal(t, 73*s, time.Since(start))
	})
}

// A buffered commit must be examined even when the timer and the minimum gap coincide.
func TestHistoryWakeAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		checked := false
		require.True(t, waitForHistory(t.Context(), wake, enrichmentPause, func(context.Context) bool {
			checked = true
			return false
		}))
		require.True(t, checked)
	})
}
