// Package idle paces background workers that sleep until they are woken or a known due time.
package idle

import (
	"context"
	"time"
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
	timer := time.NewTimer(gap)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}
	if delay <= gap {
		return ctx.Err() == nil
	}
	timer.Reset(delay - gap)
	select {
	case <-ctx.Done():
		return false
	case <-wake:
	case <-timer.C:
	}
	return ctx.Err() == nil
}
