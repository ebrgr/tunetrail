package enrichment

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestListenBrainzRetryAfterClock drives the cooldown with an injected clock: no request is sent
// before the announced wait ends and the next lookup after it reaches the server (ISSUE-086).
func TestListenBrainzRetryAfterClock(t *testing.T) {
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		header func(now time.Time) http.Header
		wait   time.Duration
	}{
		{"seconds", func(time.Time) http.Header { return http.Header{"Retry-After": {"120"}} }, 120 * time.Second},
		{"http date", func(now time.Time) http.Header {
			return http.Header{"Retry-After": {now.Add(90 * time.Second).Format(http.TimeFormat)}}
		}, 90 * time.Second},
		{"reset in wins", func(time.Time) http.Header {
			return http.Header{"Retry-After": {"10"}, "X-Ratelimit-Reset-In": {"45"}}
		}, 45 * time.Second},
		{"floor without hint", func(time.Time) http.Header { return http.Header{} }, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := start
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					for name, values := range tc.header(start) {
						w.Header()[name] = values
					}
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = fmt.Fprintf(w, `{"recording_mbid":%q,"recording_name":"Title","artist_credit_name":"Artist","release_name":"Album"}`, recordingID)
			}))
			defer server.Close()
			client := NewListenBrainz("TuneTrail/test", server.Client().Transport)
			client.endpoint = server.URL
			client.interval = 0 // Isolate the server cooldown from request pacing.
			client.now = func() time.Time { return now }
			request := ListenBrainzRequest{ProfileID: 1, Recording: true,
				Snapshot: ingest.Snapshot{Title: "Title", Artist: "Artist", Release: "Album"}}

			require.Equal(t, Failed, client.Lookup(t.Context(), "fixture-token", request).Status)
			now = start.Add(tc.wait - time.Millisecond)
			require.Equal(t, Failed, client.Lookup(t.Context(), "fixture-token", request).Status)
			require.EqualValues(t, 1, calls.Load(), "no request during the cooldown")
			now = start.Add(tc.wait)
			require.Equal(t, Found, client.Lookup(t.Context(), "fixture-token", request).Status)
			require.EqualValues(t, 2, calls.Load())
		})
	}
}

// TestLookupCooldownHints keeps the ListenBrainz-only absolute reset and the 24-hour ceiling.
func TestLookupCooldownHints(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	reset := http.Header{"X-Ratelimit-Reset": {strconv.FormatInt(now.Add(5*time.Minute).Unix(), 10)}}
	require.Equal(t, now.Add(5*time.Minute), lookupCooldown(reset, now))
	far := http.Header{"Retry-After": {"999999"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(72*time.Hour).Unix(), 10)}}
	require.Equal(t, now.Add(24*time.Hour), lookupCooldown(far, now))
	require.Equal(t, now.Add(time.Second), lookupCooldown(http.Header{"Retry-After": {"0"}}, now))
}
