package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/stretchr/testify/require"
)

// woken takes a pending wake without waiting: the hook runs inside the commit, before it returns.
func woken(wake <-chan struct{}) bool {
	select {
	case <-wake:
		return true
	default:
		return false
	}
}

// TestRelayWorkSignals follows one listen through the real store: configuration, admission, a pause,
// a manual retry and removal all wake the workers and move the next due time (ISSUE-400).
func TestRelayWorkSignals(t *testing.T) {
	_, path := relayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	configureRelayRuntime(t, s)
	ctx := t.Context()
	next := func() time.Time {
		t.Helper()
		at, err := s.NextRelayWork(ctx)
		require.NoError(t, err)
		return at
	}
	require.True(t, next().IsZero(), "nothing is queued")
	require.False(t, woken(s.RelayWake()), "looking for work raises no wake")

	relayReceipt(t, s, 1, "one", time.Now())
	require.False(t, woken(s.RelayWake()), "an unresolved receipt is not relay work")
	resolveOccurrenceFixture(t, s, nil)
	require.True(t, woken(s.RelayWake()))
	require.False(t, next().After(time.Now()))

	batch, err := s.ClaimRelayBatch(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	require.True(t, woken(s.RelayWake()), "a claim wakes the next worker")
	require.Greater(t, time.Until(next()), relayLease-10*time.Second, "a held lease is looked at when it expires")

	now := time.Now()
	_, err = s.FinishRelayBatch(ctx, batch, batch.Items, relay.Result{Class: relay.RateLimited, Status: 429, ServerWait: 2 * time.Hour}, now, false)
	require.NoError(t, err)
	require.Equal(t, now.Add(2*time.Hour).Unix(), next().Unix(), "a pause ends on time")
	execSQL(t, s, `UPDATE relay_destinations SET pause_class='auth',paused_until=NULL`)
	require.True(t, next().IsZero(), "a pause without a deadline waits for the user")

	execSQL(t, s, `UPDATE relay_destinations SET pause_class=NULL; UPDATE outbox SET state='failed',result='{"reason":"item_rejected"}',next_attempt_at=NULL`)
	require.True(t, next().IsZero())
	woken(s.RelayWake())
	var item string
	require.NoError(t, s.db.QueryRow(`SELECT id FROM outbox`).Scan(&item))
	retried, err := s.RetryRelayItem(ctx, 1, item, now)
	require.NoError(t, err)
	require.True(t, retried)
	require.True(t, woken(s.RelayWake()))
	require.Equal(t, now.Unix(), next().Unix())

	// Work refused by a full queue is due as soon as there is room.
	execSQL(t, s, `UPDATE outbox SET state='failed',result='{"reason":"queue_capacity"}',next_attempt_at=NULL`)
	require.False(t, next().IsZero())
	require.False(t, next().After(now))

	woken(s.RelayWake())
	require.NoError(t, s.DisableProfileRelay(ctx, 1))
	require.True(t, woken(s.RelayWake()), "a configuration change wakes the workers")
	require.True(t, next().IsZero())
}

// TestWorkSignalIgnoresRollback raises nothing for writes that never happened or do not matter.
func TestWorkSignalIgnoresRollback(t *testing.T) {
	_, path := relayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	tx, err := s.db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE relay_destinations SET backoff_count=1`)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.False(t, woken(s.RelayWake()))
	execSQL(t, s, `DELETE FROM sessions`)
	require.False(t, woken(s.RelayWake()))
	require.False(t, woken(s.EnrichmentWake(false)))
}

// TestEnrichmentWorkSignals covers the job that a trigger creates for an accepted listen, both
// workers' channels, and the due times of leases and retries (ISSUE-400).
func TestEnrichmentWorkSignals(t *testing.T) {
	_, path := relayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	ctx := t.Context()
	require.NoError(t, s.ConfigureEnrichment(ctx, true))
	woken(s.EnrichmentWake(false))
	woken(s.EnrichmentWake(true))
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Wake title", Artist: "Wake artist", Release: "Wake album"}, 1700000000, "wake")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.True(t, woken(s.EnrichmentWake(false)), "the trigger's insert wakes the live worker")
	require.True(t, woken(s.EnrichmentWake(true)), "one worker does not take the wake of the other")

	start := time.Now()
	next := func() time.Time {
		t.Helper()
		at, err := s.NextEnrichmentWork(ctx, start)
		require.NoError(t, err)
		return at
	}
	require.True(t, next().IsZero())
	claim, err := s.claimEnrichment(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, claim.receipt)
	require.GreaterOrEqual(t, next().Unix(), start.Unix()+enrichmentLease, "a crashed pass is recovered when its lease expires")

	// The due time of a failed pass must agree with the claim itself.
	execSQL(t, s, `UPDATE enrichment_jobs SET state='failed',lease=NULL,lease_until=NULL,attempts=2`)
	execSQL(t, s, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,finished_at) SELECT receipt_id,'navidrome-subsonic','identity','failed',? FROM enrichment_jobs`, start.Unix())
	require.Equal(t, start.Unix()+300, next().Unix())
	execSQL(t, s, `UPDATE enrichment_jobs SET attempts=6`)
	require.True(t, next().IsZero(), "exhausted jobs are never due")
	execSQL(t, s, `UPDATE enrichment_jobs SET attempts=1,state='found',lease='metadata-retry',lease_until=?`, start.Unix()+90)
	require.Equal(t, start.Unix()+90, next().Unix())
}
