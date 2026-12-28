package queue

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestForegroundPreemptsHistoricalSlot queues both classes before the next service slot opens.
func TestForegroundPreemptsHistoricalSlot(t *testing.T) {
	q := NewRequestQueue(20, 1)
	defer q.Shutdown()
	require.True(t, q.limiter.Allow())
	order := make(chan string, 2)
	job := func(name string) func(context.Context, *http.Client) RequestResult {
		return func(context.Context, *http.Client) RequestResult { order <- name; return RequestResult{} }
	}
	history := q.EnqueueContext(ingest.WithHistoricalEnrichment(t.Context()), job("history"))
	fresh := q.EnqueueContext(t.Context(), job("new listen or resolver"))
	require.NoError(t, (<-fresh).Err)
	require.NoError(t, (<-history).Err)
	require.Equal(t, "new listen or resolver", <-order)
	require.Equal(t, "history", <-order)
}

// TestCancelledHistoricalWaitDoesNotBlockForeground keeps saturation and shutdown cancellable.
func TestCancelledHistoricalWaitDoesNotBlockForeground(t *testing.T) {
	q := NewRequestQueue(100, 1)
	defer q.Shutdown()
	ctx, cancel := context.WithCancel(ingest.WithHistoricalEnrichment(t.Context()))
	cancelled := q.EnqueueContext(ctx, func(context.Context, *http.Client) RequestResult { return RequestResult{} })
	cancel()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("canceled historical waiter blocked")
	}
	next := q.EnqueueContext(t.Context(), func(context.Context, *http.Client) RequestResult { return RequestResult{Body: []byte("fresh")} })
	require.Equal(t, "fresh", string((<-next).Body))
}
