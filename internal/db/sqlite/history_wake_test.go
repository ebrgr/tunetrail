package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestHistoryLiveBurst services each wake separately so coalescing cannot hide redundant steps.
func TestHistoryLiveBurst(t *testing.T) {
	_, path := migratedRelayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	ctx := t.Context()
	r := boundaryHistory(t, s)
	for {
		found, err := s.StepHistoricalEnrichment(ctx, r)
		require.NoError(t, err)
		if !found {
			break
		}
	}
	wake := s.EnrichmentWake(true)
	woken(wake)
	s.HistoricalEnrichmentChanged(ctx)
	waiting, claims := 0, 0
	check := func() {
		t.Helper()
		require.True(t, woken(wake))
		if !s.HistoricalEnrichmentChanged(ctx) {
			return
		}
		found, err := s.StepHistoricalEnrichment(ctx, r)
		require.NoError(t, err)
		require.False(t, found)
		// An enabled, successful empty step executes one waiting check and one candidate search.
		waiting++
		claims++
	}
	for i := range 10 {
		chainReceipt(t, s, fmt.Sprintf("Live %d", i), 1700000000+int64(i))
		check()
	}
	for range 10 {
		c, err := s.claimEnrichment(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, c.lease)
		check()
		require.NoError(t, s.closeEnrichment(ctx, c, []enrichmentAnswer{{status: enrichment.Absent}}))
		check()
	}
	t.Logf("waiting=%d claim=%d", waiting, claims)
	require.Equal(t, 0, waiting)
	require.Equal(t, 0, claims)
}

// Start with a genuinely empty scan, including its one-minute cooldown.
func sleepingHistory(t *testing.T) (*Sqlite, *enrichment.Registry, string) {
	t.Helper()
	initial, path := migratedRelayStoreFixture(t)
	execSQL(t, initial, "DELETE FROM listens")
	s, _ := trackedFileStore(t, path)
	r := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Absent}
	})
	requireHistoryWake(t, s)
	found, err := s.StepHistoricalEnrichment(t.Context(), r)
	require.NoError(t, err)
	require.False(t, found)
	require.True(t, s.historyScanAfter.After(time.Now()))
	return s, r, path
}

// Service the buffered wake exactly as the idle history loop does.
func requireHistoryWake(t *testing.T, s *Sqlite) {
	t.Helper()
	require.True(t, woken(s.EnrichmentWake(true)))
	require.True(t, s.HistoricalEnrichmentChanged(t.Context()))
}

const newHistoryListen = `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,101)`

// Uncovered listens bypass the cooldown. An in-flight reconsult and the subsequent
// completion must both survive coalescing, without relying on another live write.
func TestHistoryWakeAdmission(t *testing.T) {
	s, r, _ := sleepingHistory(t)
	ctx := t.Context()
	woken(s.EnrichmentWake(false))
	execSQL(t, s, newHistoryListen)
	require.False(t, woken(s.EnrichmentWake(false)))
	requireHistoryWake(t, s)
	queued, err := s.QueueHistoricalEnrichment(ctx)
	require.NoError(t, err)
	require.True(t, queued)
	c, err := s.claimEnrichment(ingest.WithHistoricalEnrichment(ctx))
	require.NoError(t, err)
	require.NotEmpty(t, c.lease)
	requireHistoryWake(t, s)
	require.NoError(t, s.withIngestWriter(ctx, func(tx *sql.Conn) error { return restartReconsult(ctx, tx, c) }))
	requireHistoryWake(t, s)
	require.Equal(t, "pending", jobState(t, s, c.receipt))
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,70,102)`)
	requireHistoryWake(t, s)
	found, err := s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM enrichment_jobs"))
	requireHistoryWake(t, s)
	found, err = s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, scalar(t, s, "SELECT count(*) FROM enrichment_jobs"))
}

// Configuration and availability changes must reconsider existing uncovered listens.
func TestHistoryWakeProviders(t *testing.T) {
	s, r, _ := sleepingHistory(t)
	ctx := t.Context()
	require.NoError(t, s.SetEnrichmentProvider(ctx, "history-fixture", false, 100))
	requireHistoryWake(t, s)
	execSQL(t, s, newHistoryListen)
	requireHistoryWake(t, s)
	execSQL(t, s, "UPDATE enrichment_providers SET available=0")
	requireHistoryWake(t, s)
	require.NoError(t, s.SetEnrichmentProvider(ctx, "history-fixture", true, 100))
	requireHistoryWake(t, s)
	found, err := s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.False(t, found)
	execSQL(t, s, "UPDATE enrichment_providers SET available=1 WHERE id='history-fixture'")
	requireHistoryWake(t, s)
	found, err = s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.True(t, found)
}

// A fresh worker must schedule durable jobs without a wake. An earlier live deadline
// must not displace a historical retry or lease, including during overload.
func TestHistoryWakeRestartAndDeadlines(t *testing.T) {
	s, r, path := sleepingHistory(t)
	ctx := t.Context()
	execSQL(t, s, newHistoryListen)
	requireHistoryWake(t, s)
	queued, err := s.QueueHistoricalEnrichment(ctx)
	require.NoError(t, err)
	require.True(t, queued)
	now := time.Now()
	chainReceipt(t, s, "Live lease", 1700000000)
	execSQL(t, s, `UPDATE enrichment_jobs SET state='working',lease='interrupted',lease_until=?+
 CASE WHEN receipt_id IN (SELECT receipt_id FROM ingest_events WHERE source_type='enrichment-history') THEN 20 ELSE 5 END`, now.Unix())
	requireHistoryWake(t, s)
	s.Close(ctx)
	restarted, _ := trackedFileStore(t, path)
	require.NoError(t, restarted.ConfigureEnrichmentProviders(ctx, r))
	requireHistoryWake(t, restarted)
	require.False(t, woken(restarted.EnrichmentWake(true)))
	next := func() time.Time {
		t.Helper()
		at, err := restarted.NextHistoricalEnrichmentWork(ctx, now)
		require.NoError(t, err)
		return at
	}
	require.Equal(t, now.Unix()+20, next().Unix())
	execSQL(t, restarted, "UPDATE enrichment_jobs SET lease_until=0 WHERE lease_until=?", now.Unix()+20)
	requireHistoryWake(t, restarted)
	step := func() bool {
		t.Helper()
		found, err := restarted.StepHistoricalEnrichment(ctx, r)
		require.NoError(t, err)
		return found
	}
	require.True(t, step())
	execSQL(t, restarted, `UPDATE enrichment_jobs SET state='found',lease='metadata-retry',lease_until=? WHERE state='absent'`, now.Unix()+15)
	require.Equal(t, now.Unix()+15, next().Unix())
	execSQL(t, restarted, `UPDATE enrichment_jobs SET state='failed',lease=NULL,lease_until=NULL,attempts=1 WHERE state='found'`)
	execSQL(t, restarted, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,finished_at) SELECT receipt_id,'history-fixture','identity','failed',? FROM enrichment_jobs WHERE state='failed'`, now.Unix())
	require.Equal(t, now.Unix()+60, next().Unix())
	elapseBackoff(t, restarted)
	restarted.pauseRetries(now.Add(time.Minute))
	require.Equal(t, now.Add(time.Minute), next())
	require.False(t, step())
	restarted.enrichmentPause = time.Time{}
	require.True(t, step())
}

// Race a live writer with a listen-only commit. Either the current batch or the
// buffered follow-up must see the uncovered occurrence, even if the channel was full.
func TestHistoryWakeConcurrent(t *testing.T) {
	s, r, _ := sleepingHistory(t)
	ctx := t.Context()
	tx, err := s.db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(newHistoryListen)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.False(t, woken(s.EnrichmentWake(true)))
	chainReceipt(t, s, "Live concurrent", 1700000000)
	done := make(chan error, 2)
	for _, stmt := range []string{newHistoryListen, "UPDATE enrichment_jobs SET attempts=attempts+1"} {
		go func() { _, err := s.db.ExecContext(ctx, stmt); done <- err }()
	}
	wake := s.EnrichmentWake(true)
	require.True(t, woken(wake))
	changed := s.HistoricalEnrichmentChanged(ctx)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	if !changed {
		requireHistoryWake(t, s)
	}
	found, err := s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.True(t, found)
}

// Delivery bookkeeping cannot make a relay eligible, but approval and pause expiry can.
func TestHistoryWakeRelay(t *testing.T) {
	s, r, _ := sleepingHistory(t)
	ctx := t.Context()
	execSQL(t, s, `UPDATE relay_destinations SET url=?,awaiting_approval=1 WHERE profile_id=1`, enrichment.ListenBrainzBase)
	requireHistoryWake(t, s)
	execSQL(t, s, "UPDATE relay_destinations SET work_version=work_version+1")
	require.False(t, woken(s.EnrichmentWake(true)))
	execSQL(t, s, "UPDATE relay_destinations SET awaiting_approval=0 WHERE profile_id=1")
	requireHistoryWake(t, s)
	now := time.Now()
	execSQL(t, s, `UPDATE relay_destinations SET pause_class='rate_limited',paused_until=? WHERE profile_id=1`, now.Unix()+12)
	requireHistoryWake(t, s)
	found, err := s.StepHistoricalEnrichment(ctx, r)
	require.NoError(t, err)
	require.False(t, found)
	next, err := s.NextHistoricalEnrichmentWork(ctx, now)
	require.NoError(t, err)
	require.Equal(t, now.Unix()+12, next.Unix())
	require.Equal(t, next, s.historyScanAfter)
}

// Guard the positional reads in historyWrites.observe against schema changes.
func TestHistoryWakeRelayColumns(t *testing.T) {
	s, _ := relayStoreFixture(t)
	for position, want := range map[int]string{
		1: "generation", 2: "config_version", 4: "paused_until", 5: "pause_class", 11: "awaiting_approval", 12: "url",
	} {
		var name string
		require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT name FROM pragma_table_info('relay_destinations') WHERE cid=?`, position).Scan(&name))
		require.Equal(t, want, name, "relay_destinations column %d", position)
	}
}

// Overflow still runs the ordinary step, but only explicit invalidation bypasses
// the empty scan cooldown. Exercise both a single transaction and coalesced commits.
func TestHistoryWakeOverflow(t *testing.T) {
	const insert = `WITH RECURSIVE stamps(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM stamps WHERE n<?)
 INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,1,n FROM stamps`
	const providerChange = `UPDATE enrichment_providers SET priority=priority+1`
	for _, tc := range []struct {
		name  string
		sizes []int
	}{
		{"transaction", []int{maxHistoryWrites + 1}},
		{"coalesced", []int{maxHistoryWrites, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r, _ := sleepingHistory(t)
			after := s.historyScanAfter
			s.historyProfile, s.historyOccurrence = 1, 70
			for _, size := range tc.sizes {
				execSQL(t, s, insert, size)
			}
			requireHistoryWake(t, s)
			require.Equal(t, after, s.historyScanAfter)
			require.EqualValues(t, 1, s.historyProfile)
			require.EqualValues(t, 70, s.historyOccurrence)
			found, err := s.StepHistoricalEnrichment(t.Context(), r)
			require.NoError(t, err)
			require.False(t, found)
			require.Equal(t, after, s.historyScanAfter)

			// A provider change after overflow must win, even in the same transaction.
			if tc.name == "transaction" {
				require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
					if _, err := tx.ExecContext(t.Context(), insert, maxHistoryWrites+1); err != nil {
						return err
					}
					_, err := tx.ExecContext(t.Context(), providerChange)
					return err
				}))
			} else {
				for _, size := range tc.sizes {
					execSQL(t, s, insert, size)
				}
				execSQL(t, s, providerChange)
			}
			requireHistoryWake(t, s)
			require.True(t, s.historyScanAfter.IsZero())
			require.Zero(t, s.historyProfile)
			require.Zero(t, s.historyOccurrence)
			found, err = s.StepHistoricalEnrichment(t.Context(), r)
			require.NoError(t, err)
			require.True(t, found)
		})
	}
}
