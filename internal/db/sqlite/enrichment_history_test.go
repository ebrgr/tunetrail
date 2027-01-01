package sqlite

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	appsettings "github.com/ebrgr/tunetrail/internal/settings"
	"github.com/stretchr/testify/require"
)

// historyRegistry supplies a deterministic source without making external requests.
func historyRegistry(t *testing.T, s *Sqlite, lookup func(context.Context, enrichment.Request) enrichment.Result) *enrichment.Registry {
	t.Helper()
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(chainDescriptor("history-fixture", 100, enrichment.ChainIdentity), chainProvider{"fixture", lookup}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	return r
}

// TestHistoricalEnrichmentResumeAndIsolation covers receipts absent from archive and legacy imports,
// durable recovery, repeated listens, and per-profile checkpoints over a shared catalog.
func TestHistoricalEnrichmentResumeAndIsolation(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := map[int32]int{}
	r := historyRegistry(t, s, func(_ context.Context, req enrichment.Request) enrichment.Result {
		calls[req.ProfileID]++
		return enrichment.Result{Status: enrichment.Absent}
	})
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,1,90,'archive_restore')`)
	for range 2 {
		found, err := s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
		require.True(t, found)
	}
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`))
	// A restart loses only the in-memory scan cursor, never its durable jobs.
	s.historyProfile, s.historyOccurrence = 0, 0
	foundAfterRestart, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	require.True(t, foundAfterRestart)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`), "restart skips all covered occurrences in one scan")
	for range 4 {
		_, err := s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
	}
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`))
	found, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.False(t, found, "foreground worker must not take history")
	// Recover a finite lease left by a stopped process.
	c, err := s.claimEnrichment(ingest.WithHistoricalEnrichment(t.Context()))
	require.NoError(t, err)
	require.NotEmpty(t, c.lease)
	execSQL(t, s, `UPDATE enrichment_jobs SET lease_until=0 WHERE receipt_id=?`, c.receipt)
	for range 3 {
		found, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		require.True(t, found)
	}
	require.Equal(t, map[int32]int{1: 2, 2: 1}, calls)
	p, err := s.EnrichmentProgress(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, p.Completed)
	require.EqualValues(t, 2, p.Total)
	p, err = s.EnrichmentProgress(t.Context(), 2)
	require.NoError(t, err)
	require.EqualValues(t, 1, p.Completed)
	s.historyProfile, s.historyOccurrence = 0, 0
	s.historyScanAfter = time.Time{}
	for range 4 {
		_, err = s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
	}
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`))
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM listens`), "enrichment never adds a listen")
}

// TestHistoricalPauseAndDisable preserves queued work and applies both switches without restart.
func TestHistoricalPauseAndDisable(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		calls++
		return enrichment.Result{Status: enrichment.Absent}
	})
	for _, tc := range []struct{ global, history bool }{{true, false}, {false, true}, {false, false}, {true, true}} {
		require.NoError(t, s.SyncEnrichmentProviderSettings(t.Context(), []appsettings.EnrichmentProviderSetting{{ID: "history-fixture", Enabled: tc.global, Priority: 100, GlobalEnabled: &tc.global, HistoryEnabled: &tc.history}}))
		found, err := s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
		require.Equal(t, tc.global && tc.history, found)
		_, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
	}
	require.Equal(t, 1, calls)
}

// TestHistoricalFailedProviderRetriesWithoutBlockingAdmission includes failures left by queue timeouts.
func TestHistoricalFailedProviderRetriesWithoutBlockingAdmission(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	status := enrichment.Failed
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result { return enrichment.Result{Status: status} })
	_, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	found, err := s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "failed", jobState(t, s, "history:1:1"))
	// Admission and resolution remain available even while the provider is down.
	receipt := chainReceipt(t, s, "New listen during outage", 1700000999)
	require.NotEmpty(t, receipt)
	found, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.False(t, found, "retry must back off")
	execSQL(t, s, `UPDATE enrichment_provider_runs SET finished_at=0 WHERE state='failed'; UPDATE enrichment_jobs SET attempts=2 WHERE state='failed'`)
	status = enrichment.Absent
	found, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "absent", jobState(t, s, "history:1:1"))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id='history:1:1'`))
}

// TestHistoricalRecordedAbsenceSurvivesRestart uses the production MusicBrainz provider and a fresh
// client to prove durable empty answers prevent external requests after restart or repeated scans.
func TestHistoricalRecordedAbsenceSurvivesRestart(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusNotFound) }))
	defer server.Close()
	registry := func() *enrichment.Registry {
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		return r
	}
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM occurrences WHERE id=1)`, fixtureRecording)
	r := registry()
	_, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	_, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Positive(t, calls)
	require.Positive(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE profile_id=1`))
	before := calls
	r = registry()
	// Reopening the same job simulates recovery with all volatile provider caches lost.
	require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error { return reopenEnrichmentJob(t.Context(), tx, "history:1:1") }))
	_, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, before, calls, "recorded absences survive volatile caches")
}

// TestHistoricalPauseKeepsPendingAndWaitsAreScoped verifies native health counters during a
// blocked request and proves pausing never discards the durable queued work.
func TestHistoricalPauseKeepsPendingAndWaitsAreScoped(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	r := historyRegistry(t, s, func(ctx context.Context, _ enrichment.Request) enrichment.Result {
		ingest.ObserveWait(ctx, true)
		defer ingest.ObserveWait(ctx, false)
		close(started)
		select {
		case <-ctx.Done():
			return enrichment.Result{Status: enrichment.Failed}
		case <-release:
			return enrichment.Result{Status: enrichment.Absent}
		}
	})
	_, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	s.enrichmentHistory.Store(false)
	found, err := s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, "pending", jobState(t, s, "history:1:1"))
	s.enrichmentHistory.Store(true)
	done := make(chan error, 1)
	go func() { _, err := s.ResolveNextHistoricalEnrichmentChain(t.Context(), r); done <- err }()
	<-started
	p, err := s.EnrichmentProgress(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 1, p.Waiting)
	other, err := s.EnrichmentProgress(t.Context(), 2)
	require.NoError(t, err)
	require.Zero(t, other.Waiting)
	close(release)
	require.NoError(t, <-done)
	p, err = s.EnrichmentProgress(t.Context(), 1)
	require.NoError(t, err)
	require.Zero(t, p.Waiting)
}

// TestHistoricalPartialSuccessRetriesMissingSourceWork preserves useful metadata while scheduling
// the unfinished lookup from metadata_retries, even though the aggregate status was found.
func TestHistoricalPartialSuccessRetriesMissingSourceWork(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	partial := true
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		if partial {
			return enrichment.Result{Status: enrichment.Found, Retryable: true}
		}
		return enrichment.Result{Status: enrichment.Absent}
	})
	_, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	_, err = s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_retries`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id='history:1:1' AND lease='metadata-retry'`))
	execSQL(t, s, `UPDATE enrichment_jobs SET lease_until=0 WHERE receipt_id='history:1:1'`)
	partial = false
	found, err := s.ResolveNextHistoricalEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_retries`))
}
