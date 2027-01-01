package sqlite

import (
	"database/sql"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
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
	_, path := migratedRelayStoreFixture(t)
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
	_, path := migratedRelayStoreFixture(t)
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

// TestIngestWorkSignals compares the scheduler's deadlines with real receipt claims.
func TestIngestWorkSignals(t *testing.T) {
	_, path := migratedRelayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	s.ingestClock = func() time.Time { return now }
	next := func() time.Time {
		t.Helper()
		at, err := s.NextIngestWork(ctx)
		require.NoError(t, err)
		return at
	}
	claim := func() claimedReceipt {
		t.Helper()
		receipt, _, _, err := s.claimNextIngest(ctx)
		require.NoError(t, err)
		return receipt
	}
	require.True(t, next().IsZero())
	require.False(t, woken(s.IngestWake()))
	execSQL(t, s, "UPDATE relay_destinations SET backoff_count=1")
	require.False(t, woken(s.IngestWake()), "relay updates are independent")

	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Artist: "Ingest", Title: "Work"}, now.Unix(), "ingest")
	require.True(t, woken(s.IngestWake()), "admission wakes the receipt worker")
	require.Equal(t, time.Unix(0, 0), next(), "NULL deadlines are already due")
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE ingest_events SET next_attempt_at=unixepoch() WHERE receipt_id=?", id)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.False(t, woken(s.IngestWake()), "rolled back receipts do not wake the worker")

	first := claim()
	require.Equal(t, id, first.id)
	require.True(t, woken(s.IngestWake()), "the claim itself changes the lease")
	expiry := now.Add(ingestLease)
	require.Equal(t, expiry, next())
	require.Empty(t, claim().id)
	now = expiry
	second := claim()
	require.Equal(t, id, second.id, "a lease can be reclaimed at its expiry")
	require.NotEqual(t, first.lease, second.lease)

	retry := now.Add(ingestLease + time.Minute)
	execSQL(t, s, "UPDATE ingest_events SET state='retryable',next_attempt_at=? WHERE receipt_id=?", retry.Unix(), id)
	require.Equal(t, retry, next(), "both lease and retry must elapse")
	now = retry.Add(-time.Second)
	require.Empty(t, claim().id)
	now = retry
	require.Equal(t, id, claim().id)

	execSQL(t, s, `UPDATE ingest_events SET parked_at=?,park_reason='test',lease_owner=NULL,lease_until=NULL
		WHERE receipt_id=?`, now.Unix(), id)
	require.True(t, next().IsZero(), "parked receipts have no deadline")
	require.Empty(t, claim().id)
	woken(s.IngestWake())
	require.NoError(t, s.ReprocessIngest(ctx, 1, 1, id))
	require.True(t, woken(s.IngestWake()), "manual retry wakes the worker")
	require.Equal(t, now, next())
	resolveOccurrenceFixture(t, s, nil)
	require.True(t, woken(s.IngestWake()), "resolution writes also signal")
	require.True(t, next().IsZero())
	require.False(t, woken(s.IngestWake()), "an idle read raises no wake")

	untracked := &Sqlite{db: s.db}
	require.Nil(t, untracked.IngestWake())
	at, err := untracked.NextIngestWork(ctx)
	require.NoError(t, err)
	require.True(t, at.IsZero())
}

// TestIngestWakeSettlesCommit holds a write open after simulating the early hook.
func TestIngestWakeSettlesCommit(t *testing.T) {
	_, path := migratedRelayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	ctx := t.Context()
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Artist: "Commit", Title: "Lease"}, 1700000000, "early-hook")
	deadline := time.Unix(1700000300, 0)
	execSQL(t, s, "UPDATE ingest_events SET next_attempt_at=? WHERE receipt_id=?", deadline.Unix(), id)
	woken(s.IngestWake())
	_, err := s.NextIngestWork(ctx)
	require.NoError(t, err)

	// Read through a connection that returns BUSY immediately if settling needs the writer lock.
	reader, err := sql.Open("sqlite", sqliteURI(path)+"?mode=rw&_pragma=busy_timeout(0)")
	require.NoError(t, err)
	defer reader.Close()
	waiter := &Sqlite{db: reader, changes: s.changes}
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "UPDATE ingest_events SET next_attempt_at=NULL WHERE receipt_id=?", id)
	require.NoError(t, err)
	s.changes.ingest.raise()
	require.True(t, woken(waiter.IngestWake()))
	_, err = waiter.NextIngestWork(ctx)
	var busy *sqlite.Error
	require.ErrorAs(t, err, &busy, "a read alone could see the stale retry time")
	require.Equal(t, sqlitecodes.SQLITE_BUSY, busy.Code())
	require.NoError(t, tx.Commit())
	at, err := waiter.NextIngestWork(ctx)
	require.NoError(t, err)
	require.Equal(t, time.Unix(0, 0), at)
}

// TestIngestDeadlineQueryPlan checks the existing partial index with a large queue.
func TestIngestDeadlineQueryPlan(t *testing.T) {
	_, path := migratedRelayStoreFixture(t)
	s, _ := trackedFileStore(t, path)
	now := time.Unix(1700000000, 0)
	relayReceipt(t, s, 1, "example", now)
	execSQL(t, s, `WITH RECURSIVE fixture(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM fixture WHERE n<20000)
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,
		adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,
		original_snapshot,snapshot_digest,digest_version,state,next_attempt_at)
		SELECT 'generated-'||n,profile_id,source_instance_id,schema_version,source_type,
		adapter_version,batch_id,n,operation,received_at+n,listened_at,time_precision,time_semantics,
		original_snapshot,snapshot_digest,digest_version,iif(n%2=0,'retryable','pending_identity'),received_at+n
		FROM fixture CROSS JOIN ingest_events WHERE receipt_id='example'`)
	execSQL(t, s, "UPDATE ingest_events SET next_attempt_at=? WHERE receipt_id='example'", now.Unix()+60)
	execSQL(t, s, "ANALYZE")
	var node, parent, unused int
	var detail string
	err := s.db.QueryRow("EXPLAIN QUERY PLAN "+nextIngestDeadline).Scan(&node, &parent, &unused, &detail)
	require.NoError(t, err)
	require.Contains(t, detail, "USING INDEX idx_ingest_resolver_queue")
	t.Log(detail)
	at, err := s.NextIngestWork(t.Context())
	require.NoError(t, err)
	require.Equal(t, now.Add(2*time.Second), at)
}

// TestEnrichmentWorkSignals covers the job that a trigger creates for an accepted listen, both
// workers' channels, and the due times of leases and retries (ISSUE-400).
func TestEnrichmentWorkSignals(t *testing.T) {
	_, path := migratedRelayStoreFixture(t)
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
