// Package idle paces background workers that sleep until they are woken or a known due time.
package idle

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
)

// Max caps every wait. It covers work this process cannot be told about, such as a write made by
// another process or a due time missed while the machine slept.
const Max = time.Minute

// Until returns the wait from now to next, between 0 and Max. A zero next means nothing is scheduled.
func Until(next, now time.Time) time.Duration {
	if next.IsZero() {
		return Max
	}
	return min(max(next.Sub(now), 0), Max)
}

// Wait sleeps for gap and then until wake or until delay has passed since the call. A wake raised
// during the gap stays buffered in its channel, so it is served late but never lost: the gap keeps a
// worker from spinning on the wakes its own writes raise. It reports false when ctx ends.
func Wait(ctx context.Context, wake <-chan struct{}, gap, delay time.Duration) bool {
	return WaitWithCeiling(ctx, wake, gap, delay, delay == Max)
}

// WaitWithCeiling retains the original ceiling when intervening signals shorten the delay.
func WaitWithCeiling(ctx context.Context, wake <-chan struct{}, gap, delay time.Duration, ceiling bool) bool {
	timer := time.NewTimer(gap)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}
	if delay <= gap {
		if ctx.Err() != nil {
			return false
		}
		logger.Wake(ctx, false, ceiling)
		return true
	}
	timer.Reset(delay - gap)
	signal := false
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		signal = true
	case <-timer.C:
	}
	if ctx.Err() != nil {
		return false
	}
	logger.Wake(ctx, signal, ceiling)
	return true
}
