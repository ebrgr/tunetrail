package sqlite

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/stretchr/testify/require"
)

// TestMusicBrainzTimeoutKeepsAttempts uses a real HTTP client deadline over a socket-free fixture.
func TestMusicBrainzTimeoutKeepsAttempts(t *testing.T) {
	withFakeClock(t, func(t *testing.T) {
		s := convertedOccurrenceFixture(t)
		calls := 0
		slow := true
		transport := lookup175Transport(func(req *http.Request) (*http.Response, error) {
			calls++
			if slow {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			time.Sleep(12 * time.Second)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"recordings":[]}`))}, nil
		})
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		provider := newMusicBrainzProvider(t, "http://127.0.0.1", "test", chainMusicBrainzBudget{client})
		registry := enrichment.NewRegistry()
		descriptor := enrichment.MusicBrainzDescriptor
		descriptor.Chains = []enrichment.Chain{enrichment.ChainIdentity}
		require.NoError(t, registry.Register(descriptor, provider))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
		id := chainReceipt(t, s, "MusicBrainz timeout", 1700000001)

		step := func() bool {
			found, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			return found
		}
		for i := range enrichmentMaxAttempts + 1 {
			start := time.Now()
			require.True(t, step())
			require.Equal(t, 15*time.Second, time.Since(start))
			require.Equal(t, i+1, calls)
			require.Equal(t, "failed", jobState(t, s, id))
			require.Zero(t, scalar(t, s, `SELECT max(attempts) FROM enrichment_jobs`))

			elapseBackoff(t, s)
			require.False(t, step(), "timeouts defer retries through the overload pause")
			next, err := s.NextEnrichmentWork(t.Context(), time.Now())
			require.NoError(t, err)
			require.Equal(t, s.retryPause(), next)
			require.Positive(t, time.Until(next))
			time.Sleep(time.Until(next))
		}
		slow = false
		require.True(t, step())
		require.Equal(t, "absent", jobState(t, s, id), "a 12-second answer completes enrichment")
	})
}

// TestOverloadedSourceKeepsAttempts402 pauses retries without spending attempts, still works on new
// listens, and resumes when the pause ends.
func TestOverloadedSourceKeepsAttempts402(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	busy := true
	calls := 0
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		calls++
		if busy {
			return enrichment.Result{Status: enrichment.Failed, Failure: "http_503", BusyUntil: time.Now().Add(time.Minute)}
		}
		return enrichment.Result{Status: enrichment.Absent}
	})
	step := func() bool {
		found, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		return found
	}
	first := chainReceipt(t, s, "First", 1700000001)
	require.True(t, step())
	require.Equal(t, "failed", jobState(t, s, first))
	require.Equal(t, 0, scalar(t, s, `SELECT max(attempts) FROM enrichment_jobs`))

	elapseBackoff(t, s)
	require.False(t, step(), "no retry during the pause")
	next, err := s.NextEnrichmentWork(t.Context(), time.Now())
	require.NoError(t, err)
	require.Equal(t, s.retryPause(), next, "the worker sleeps until the pause ends")
	chainReceipt(t, s, "Second", 1700000002)
	require.True(t, step(), "new listens are not paused")
	require.Equal(t, 2, calls)

	// Far more overloaded passes than the attempt limit leave the job retryable.
	for range 2 * enrichmentMaxAttempts {
		elapseBackoff(t, s)
		s.enrichmentPause = time.Time{}
		require.True(t, step())
	}
	busy = false
	s.enrichmentPause = time.Time{}
	for range 2 {
		elapseBackoff(t, s)
		require.True(t, step())
	}
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE state='failed'`))
}

// TestOverloadAndOtherFailureSpendsAttempt402 counts a pass in which another source also failed.
func TestOverloadAndOtherFailureSpendsAttempt402(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	for id, result := range map[string]enrichment.Result{
		"busy-fixture":   {Status: enrichment.Failed, BusyUntil: time.Now().Add(time.Minute)},
		"broken-fixture": {Status: enrichment.Failed},
	} {
		require.NoError(t, r.Register(chainDescriptor(id, 100+len(id), enrichment.ChainIdentity),
			chainProvider{"https://" + id + ".test", func(context.Context, enrichment.Request) enrichment.Result { return result }}))
	}
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	chainReceipt(t, s, "Fails twice", 1700000001)
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT max(attempts) FROM enrichment_jobs`))
}
