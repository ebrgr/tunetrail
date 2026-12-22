package sqlite

import (
	"bytes"
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// elapseBackoff makes every stored failure old enough to be due, as happens when one pass over the
// failed jobs takes longer than the retry delay.
func elapseBackoff(t *testing.T, s *Sqlite) {
	t.Helper()
	execSQL(t, s, `UPDATE enrichment_provider_runs SET finished_at=0; UPDATE enrichment_jobs SET lease_until=0 WHERE lease='metadata-retry'`)
}

// TestHistoricalFailuresDoNotStarveAdmission keeps a failed job always due and requires the worker
// to go on admitting pending history, then to stop retrying (ISSUE-397).
func TestHistoricalFailuresDoNotStarveAdmission(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		calls++
		return enrichment.Result{Status: enrichment.Failed}
	})
	for range 8 {
		_, err := s.StepHistoricalEnrichment(t.Context(), r)
		require.NoError(t, err)
		elapseBackoff(t, s)
	}
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`), "failures must not block admission")
	for range 40 {
		_, err := s.StepHistoricalEnrichment(t.Context(), r)
		require.NoError(t, err)
		elapseBackoff(t, s)
	}
	require.Equal(t, 3*enrichmentMaxAttempts, calls, "retries are bounded")
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE state='failed'`))
}

// TestLiveFailuresDoNotStarveNewListens covers the same ordering defect in the live worker.
func TestLiveFailuresDoNotStarveNewListens(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Failed}
	})
	old := chainReceipt(t, s, "Keeps failing", 1700000001)
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, "failed", jobState(t, s, old))
	elapseBackoff(t, s)
	fresh := chainReceipt(t, s, "Arrived later", 1700000002)
	_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, "failed", jobState(t, s, fresh), "new work goes before retries")
}

// TestEnrichmentRetryDelayGrows checks each step of the backoff schedule (ISSUE-397).
func TestEnrichmentRetryDelayGrows(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Failed}
	})
	chainReceipt(t, s, "Keeps failing", 1700000001)
	step := func(age int) bool {
		if age > 0 {
			execSQL(t, s, `UPDATE enrichment_provider_runs SET finished_at=unixepoch()-?`, age)
		}
		found, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		return found
	}
	require.True(t, step(0))
	for _, delay := range []int{60, 300, 1800, 7200, 43200} {
		require.False(t, step(delay-30), "too early for %ds", delay)
		require.True(t, step(delay+1), "due after %ds", delay)
	}
	require.False(t, step(1_000_000), "attempts exhausted")
}

// TestEnrichmentFailureIsLogged checks the reason and attempt reach the log, and that the provider
// instance, which may carry credentials, does not (ISSUE-397).
func TestEnrichmentFailureIsLogged(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := enrichment.NewRegistry()
	fail := func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Failed, Failure: "http_503"}
	}
	require.NoError(t, r.Register(chainDescriptor("history-fixture", 100, enrichment.ChainIdentity), chainProvider{"https://user:secret@example.test", fail}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	chainReceipt(t, s, "Keeps failing", 1700000001)
	var out bytes.Buffer
	log := zerolog.New(&out)
	_, err := s.ResolveNextEnrichmentChain(logger.NewContext(&log), r)
	require.NoError(t, err)
	require.Contains(t, out.String(), `"reason":"http_503"`)
	require.Contains(t, out.String(), `"attempt":1`)
	require.NotContains(t, out.String(), "secret")
}

// TestEnrichmentRestartDuringRetryKeepsRetrying covers a process restart in the middle of a retry
// pass: the expired lease is recovered once, without giving up the partial success (ISSUE-397).
func TestEnrichmentRestartDuringRetryKeepsRetrying(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Found, Retryable: true}
	})
	id := chainReceipt(t, s, "Partial", 1700000001)
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, "found", jobState(t, s, id))
	elapseBackoff(t, s)
	// Each claim below is abandoned, as a restart would do.
	abandon := func() enrichmentClaim {
		c, err := s.claimEnrichment(t.Context())
		require.NoError(t, err)
		execSQL(t, s, `UPDATE enrichment_jobs SET lease_until=0 WHERE receipt_id=? AND state='working'`, id)
		return c
	}
	require.Equal(t, 2, abandon().attempts, "the retry pass")
	recovered := abandon()
	require.NotEmpty(t, recovered.lease, "one restart must not close the job")
	require.Equal(t, 2, recovered.attempts, "recovery does not spend the retry budget")
	require.Empty(t, abandon().lease, "a pass that keeps dying is still closed")
	require.Equal(t, "failed", jobState(t, s, id))
}
