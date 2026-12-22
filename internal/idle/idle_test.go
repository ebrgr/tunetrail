package idle

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestWait covers the four ways a wait ends, on a fake clock.
func TestWait(t *testing.T) {
	for _, tc := range []struct {
		name             string
		gap, delay, wake time.Duration // a negative wake never comes
		want             time.Duration
	}{
		{"wake after the gap", time.Second, time.Minute, 5 * time.Second, 5 * time.Second},
		{"wake during the gap is kept", time.Second, time.Minute, 0, time.Second},
		{"due time", time.Second, 7 * time.Second, -1, 7 * time.Second},
		{"delay inside the gap ignores the wake", time.Second, 0, 0, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wake := make(chan struct{}, 1)
				if tc.wake >= 0 {
					go func() { time.Sleep(tc.wake); wake <- struct{}{} }()
				}
				start := time.Now()
				require.True(t, Wait(t.Context(), wake, tc.gap, tc.delay))
				require.Equal(t, tc.want, time.Since(start))
			})
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.False(t, Wait(ctx, nil, time.Hour, time.Hour))
}

func TestUntil(t *testing.T) {
	now := time.Unix(1000, 0)
	require.Equal(t, Max, Until(time.Time{}, now))
	require.Equal(t, time.Duration(0), Until(now.Add(-time.Hour), now))
	require.Equal(t, 5*time.Second, Until(now.Add(5*time.Second), now))
	require.Equal(t, Max, Until(now.Add(time.Hour), now))
}
