package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestRelayOutboxClaims exercises accepted/duplicate decisions, fencing, ordering and both formats.
func TestRelayOutboxClaims(t *testing.T) {
	s, path := migratedRelayStoreFixture(t)
	ctx := t.Context()
	instant := time.Now().UTC().Truncate(time.Second)
	for i, id := range []string{"one", "duplicate", "two"} {
		stamp := instant
		if i == 2 {
			stamp = stamp.Add(time.Hour)
		}
		relayReceipt(t, s, 1, id, stamp)
	}
	for range 3 {
		resolveOccurrenceFixture(t, s, nil)
	}
	require.Equal(t, 2, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE state='duplicate'"))
	execSQL(t, s, `UPDATE outbox SET format_version=2 WHERE event_id=(SELECT event_id FROM ingest_events WHERE receipt_id='two')`)
	other, err := openExisting(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, other.Close()) })
	competitor := &Sqlite{db: other}
	configureRelayRuntime(t, competitor)
	now := time.Now().Add(time.Minute)
	first, err := s.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.Equal(t, 4, first.PostBudget)
	stolen, err := competitor.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Empty(t, stolen.Items)
	for _, item := range first.Items {
		body, err := s.RelayPayload(ctx, first, item)
		require.NoError(t, err)
		require.Contains(t, string(body), "Relay Track")
		version := scalar(t, s, "SELECT format_version FROM outbox WHERE id=?", item.ID)
		if version == 1 {
			require.Contains(t, string(body), `Artist \u0026 Co`)
		} else {
			require.Contains(t, string(body), "Artist & Co")
		}
		wrong := first
		wrong.Profile = 2
		_, err = s.RelayPayload(ctx, wrong, item)
		require.ErrorIs(t, err, db.ErrNotFound)
	}
	late := now.Add(3 * time.Minute)
	execSQL(t, s, "UPDATE relay_destinations SET pause_class='server',paused_until=1,backoff_count=3 WHERE profile_id=1")
	finished, err := s.FinishRelayBatch(ctx, first, first.Items[:1], relay.Result{Class: relay.Success, Status: 200}, late, false)
	require.NoError(t, err)
	require.True(t, finished)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND pause_class IS NULL AND paused_until IS NULL AND backoff_count=0"))
	second, err := competitor.ClaimRelayBatch(ctx, late)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	finished, err = s.FinishRelayBatch(ctx, first, first.Items[1:], relay.Result{Class: relay.Success, Status: 200}, late, true)
	require.NoError(t, err)
	require.False(t, finished)
	renewed, err := competitor.RenewRelayBatch(ctx, second, late)
	require.NoError(t, err)
	require.True(t, renewed)
	finished, err = competitor.FinishRelayBatch(ctx, second, second.Items, relay.Result{Class: relay.Success, Status: 200, RemainingZero: true, ServerWait: time.Minute}, late, true)
	require.NoError(t, err)
	require.True(t, finished)
	require.Equal(t, 2, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='sent'"))
	require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.EqualValues(t, late.Add(time.Minute).Unix(), scalar(t, s, "SELECT paused_until FROM relay_destinations WHERE profile_id=1"))
	require.Zero(t, scalar(t, s, "SELECT backoff_count FROM relay_destinations WHERE profile_id=1"))
}

// TestRelayClaimOrder sends the longest waiting items first and breaks ties by
// ID. The due times go against the ID order, so a wrong comparator fails. A
// removed sort goes unnoticed: SQLite happens to return the rows already ordered.
func TestRelayClaimOrder(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	for i, id := range []string{"first", "second", "third"} {
		relayReceipt(t, s, 1, id, now.Add(time.Duration(i)*time.Hour))
		resolveOccurrenceFixture(t, s, nil)
	}
	for event, row := range map[string]struct {
		id  string
		due int64
	}{
		"first":  {"item-c", now.Unix() - 30},
		"second": {"item-a", now.Unix() - 10},
		"third":  {"item-b", now.Unix() - 10},
	} {
		execSQL(t, s, `UPDATE outbox SET id=?,next_attempt_at=?
			WHERE event_id=(SELECT event_id FROM ingest_events WHERE receipt_id=?)`, row.id, row.due, event)
	}
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	var order []string
	for _, item := range batch.Items {
		order = append(order, item.ID)
	}
	require.Equal(t, []string{"item-c", "item-a", "item-b"}, order)
}

// TestRelayBatchWritesUseIDs leaves an unrelated row untouched even if it has the same lease owner.
func TestRelayBatchWritesUseIDs(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC()
	relayReceipt(t, s, 1, "first", now)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	relayReceipt(t, s, 1, "other", now.Add(time.Hour))
	resolveOccurrenceFixture(t, s, nil)
	execSQL(t, s, `UPDATE outbox SET lease_owner=?,lease_until=1 WHERE id<>?`, batch.Owner, batch.Items[0].ID)
	renewed, err := s.RenewRelayBatch(t.Context(), batch, now)
	require.NoError(t, err)
	require.True(t, renewed)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE lease_until=1"))
	_, err = s.FinishRelayBatch(t.Context(), batch, nil, relay.Result{}, now, true)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE lease_until=1"))
}

// TestRelayLeaseQueryPlans records the scan and indexed forms for renewal and release.
func TestRelayLeaseQueryPlans(t *testing.T) {
	s, _ := relayStoreFixture(t)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM pragma_index_list('outbox') WHERE name='sqlite_autoindex_outbox_1' AND origin='pk'"))
	cases := []struct {
		name, query string
		args        []any
	}{
		{"renew-before", `UPDATE outbox SET lease_until=? WHERE profile_id=? AND lease_owner=?`, []any{1, 1, "fixture"}},
		{"release-before", `UPDATE outbox SET state='retryable',next_attempt_at=?,lease_owner=NULL,lease_until=NULL WHERE profile_id=? AND lease_owner=? AND ` + relayDue, []any{1, 1, "fixture"}},
		{"renew-after", renewRelayItems, []any{1, `["item"]`, 1, 1, 1, "fixture"}},
		{"release-after", releaseRelayItems, []any{1, `["item"]`, 1, 1, 1, "fixture"}},
		{"expire-due", expireRelayWork + relayDue + " LIMIT 100)", []any{1, 1, 1, 1, 1}},
		{"expire-capacity", expireRelayWork + relayCapacity + " LIMIT 100)", []any{1, 1, 1, 1, 1}},
	}
	for _, tc := range cases {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		require.NoError(t, err)
		var steps []string
		for rows.Next() {
			var a, b, c int
			var detail string
			require.NoError(t, rows.Scan(&a, &b, &c, &detail))
			steps = append(steps, detail)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		t.Logf("%s: %s", tc.name, strings.Join(steps, " | "))
		if strings.HasSuffix(tc.name, "-after") {
			require.Contains(t, steps[0], "sqlite_autoindex_outbox_1 (id=?)")
		}
	}
}

// TestRelayPauseAndCancellation distinguishes destination failures from item rejection.
func TestRelayPauseAndCancellation(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	relayReceipt(t, s, 1, "one", now)
	relayReceipt(t, s, 2, "two", now)
	resolveOccurrenceFixture(t, s, nil)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.EqualValues(t, 1, batch.Profile)
	_, err = s.FinishRelayBatch(t.Context(), batch, batch.Items, relay.Result{Class: relay.Auth, Status: 401}, now, false)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=1 AND pause_class='auth' AND paused_until IS NULL"))
	next, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.EqualValues(t, 2, next.Profile)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.FinishRelayBatch(ctx, next, next.Items, relay.Result{Class: relay.Transient}, now, false)
	require.NoError(t, err)
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox WHERE attempt_count<>0 OR lease_owner IS NOT NULL"))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=2 AND pause_class IS NOT NULL"))
	next, err = s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	_, err = s.FinishRelayBatch(t.Context(), next, next.Items, relay.Result{Class: relay.BadRequest, Status: 413}, now, true)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE profile_id=2 AND attempt_count=1 AND state='failed'"))
	execSQL(t, s, "UPDATE outbox SET lease_owner='dead-worker',lease_until=? WHERE profile_id=1", now.Add(time.Minute).Unix())
	expired, err := s.ExpireRelayWork(t.Context(), 1, now.Add(relayMaxAge+time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 1, expired)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE profile_id=1 AND json_extract(result,'$.reason')='expired'"))
	require.Equal(t, 2, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE state='accepted'"))
}

// TestRelayOccurrenceIntent verifies the occurrence path and pending decision suppression.
func TestRelayOccurrenceIntent(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	relayReceipt(t, s, 1, "accepted", now)
	relayReceipt(t, s, 1, "ambiguous", now.Add(time.Hour))
	// An accepted release-less snapshot has the same delivery intent.
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,
		received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version)
		VALUES('missing',1,'origin:1',1,'listenbrainz','1','missing',0,'single',?,?,'second','start',
		'{"artist":"Artist","title":"Missing release"}','fixture','1')`, now.Unix(), now.Add(2*time.Hour).Unix())
	execSQL(t, s, `UPDATE ingest_events SET stored_reason_codes='["client_batch_conflict"]' WHERE receipt_id='ambiguous'`)
	for range 3 {
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	}
	// A repeat may close as a duplicate after the original intent has been written.
	relayReceipt(t, s, 1, "accepted-repeat", now)
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN ingest_events original USING(profile_id,event_id)
		WHERE e.receipt_id='accepted-repeat' AND original.receipt_id='accepted' AND e.state='duplicate'`))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE receipt_id='ambiguous' AND state='pending_duplicate'"))
	require.Greater(t, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE state='accepted'"), 0)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE receipt_id='missing' AND state='accepted'"))
	require.Equal(t, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE state='accepted'"),
		scalar(t, s, "SELECT count(*) FROM outbox WHERE format_version=1 AND delivery_key=event_id"))
}

// TestRelaySourceRevisionAndMerge keeps the accepted payload stable after catalog updates.
func TestRelaySourceRevisionAndMerge(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	relayReceipt(t, s, 1, "source-revised", now)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	payload, err := s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.NoError(t, err)
	execSQL(t, s, `INSERT INTO ingest_revisions
		SELECT profile_id,receipt_id,resolution_version+1,'user',duplicate_decision,reason_codes,evidence,rule_version,unixepoch()
		FROM ingest_events WHERE receipt_id='source-revised';
		UPDATE ingest_events SET resolution_version=resolution_version+1 WHERE receipt_id='source-revised'`)
	require.NoError(t, s.MergeTracks(t.Context(), 1, 70))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM ingest_events WHERE receipt_id='source-revised' AND occurrence_id=1 AND state='accepted'"))
	after, err := s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.NoError(t, err)
	require.Equal(t, payload, after)
}

// TestRelayHistoryDeletion removes open claims and sent records together with their events.
func TestRelayHistoryDeletion(t *testing.T) {
	for _, operation := range []string{"single", "track", "album", "artist", "purge"} {
		t.Run(operation, func(t *testing.T) {
			s, _ := relayStoreFixture(t)
			ctx := db.WithProfile(t.Context(), 1)
			now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
			relayReceipt(t, s, 1, "sent-source", now)
			relayReceipt(t, s, 1, "open-source", now.Add(time.Hour))
			resolveOccurrenceFixture(t, s, nil)
			resolveOccurrenceFixture(t, s, nil)
			batch, err := s.ClaimRelayBatch(ctx, now)
			require.NoError(t, err)
			require.Len(t, batch.Items, 2)
			var sent, open relay.Item
			for _, item := range batch.Items {
				if scalar(t, s, `SELECT count(*) FROM outbox o JOIN ingest_events e ON e.event_id=o.event_id
					WHERE o.id=? AND e.receipt_id='sent-source'`, item.ID) == 1 {
					sent = item
				} else {
					open = item
				}
			}
			_, err = s.FinishRelayBatch(ctx, batch, []relay.Item{sent}, relay.Result{Class: relay.Success, Status: 200}, now, false)
			require.NoError(t, err)
			switch operation {
			case "single":
				require.NoError(t, s.DeleteListen(ctx, 1, now))
				require.NoError(t, s.DeleteListen(ctx, 1, now.Add(time.Hour)))
			case "track", "album", "artist":
				plan, err := s.PreviewProfileDelete(ctx, 1, operation, 1)
				require.NoError(t, err)
				_, err = s.ApplyProfileDelete(ctx, plan)
				require.NoError(t, err)
			case "purge":
				require.NoError(t, s.PurgeAllData(ctx))
			}
			require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox"))
			require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
			_, err = s.RelayPayload(ctx, batch, open)
			require.ErrorIs(t, err, db.ErrNotFound)
			renewed, err := s.RenewRelayBatch(ctx, batch, now)
			require.NoError(t, err)
			require.False(t, renewed)
			_, err = s.FinishRelayBatch(ctx, batch, []relay.Item{open}, relay.Result{Class: relay.Success, Status: 200}, now, true)
			require.NoError(t, err)
			_, err = s.ExpireRelayWork(ctx, 1, now.Add(30*24*time.Hour))
			require.NoError(t, err)
			require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox"))
			require.NoError(t, checkIntegrity(s.db))
		})
	}
}

// TestRelayConfigurationTransitions checks canonical URL equivalence and generation fencing.
func TestRelayConfigurationTransitions(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	relayReceipt(t, s, 1, "receipt", time.Now())
	resolveOccurrenceFixture(t, s, nil)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "HTTPS://relay.TEST.:443/prefix/", "relay-fixture"))
	require.Equal(t, 1, scalar(t, s, "SELECT config_version FROM relay_destinations WHERE profile_id=1"))

	require.NoError(t, s.SetProfileRelay(ctx, 1, "https://relay.test/prefix", "rotated"))
	require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.Equal(t, 2, scalar(t, s, "SELECT generation FROM relay_destinations WHERE profile_id=1 AND awaiting_approval=0"))
	require.NoError(t, s.SetProfileRelay(ctx, 1, "https://relay.test/changed", "rotated"))
	require.Equal(t, 3, scalar(t, s, "SELECT generation FROM relay_destinations WHERE profile_id=1"))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='pending' AND relay_generation=1"))
	require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	empty, err := s.ClaimRelayBatch(ctx, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Empty(t, empty.Items)
	_, err = s.ExpireRelayWork(ctx, 1, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='failed' AND json_extract(result,'$.reason')='destination_changed'"))
	require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.Error(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "relay.test:443", Prefix: netip.MustParsePrefix("100.64.0.0/10"), Private: true}))
	require.Error(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "relay.test:443", Prefix: netip.MustParsePrefix("::/0"), Private: true}))
	require.NoError(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "RELAY.TEST.:443", Prefix: netip.MustParsePrefix("10.0.0.1/32"), Private: true}))
	require.Error(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "relay.test:443", Prefix: netip.MustParsePrefix("8.8.8.8/32"), Private: true}))
	require.Error(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "relay.test:80", Prefix: netip.MustParsePrefix("10.0.0.1/32"), HTTP: true}))
	require.NoError(t, s.SetRelayPermission(ctx, 1, RelayPermission{HostPort: "relay.test:80", HTTP: true}))
	list, err := s.RelayPermissions(ctx, 2)
	require.NoError(t, err)
	require.Empty(t, list)
}

// TestRelayGenerationFencesClaim protects new work from a previous URL's lease.
func TestRelayGenerationFencesClaim(t *testing.T) {
	s, _ := relayStoreFixture(t)
	ctx := t.Context()
	now := time.Now().Add(time.Minute).UTC()
	relayReceipt(t, s, 1, "old", now)
	resolveOccurrenceFixture(t, s, nil)
	old, err := s.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Len(t, old.Items, 1)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "https://new.test/prefix", "fixture"))
	relayReceipt(t, s, 1, "new", now.Add(time.Hour))
	resolveOccurrenceFixture(t, s, nil)
	page, err := s.RelayDeliveries(ctx, 1, "")
	require.NoError(t, err)
	require.Len(t, page, 2)
	var stale, pending int
	for _, item := range page {
		switch item.State {
		case "failed":
			require.Equal(t, "destination_changed", item.Reason)
			stale++
		case "pending":
			pending++
		}
	}
	require.Equal(t, 1, stale)
	require.Equal(t, 1, pending)

	busy, err := s.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Empty(t, busy.Items)
	renewed, err := s.RenewRelayBatch(ctx, old, now)
	require.NoError(t, err)
	require.False(t, renewed)
	finished, err := s.FinishRelayBatch(ctx, old, old.Items, relay.Result{Class: relay.Success, Status: 200}, now, true)
	require.NoError(t, err)
	require.False(t, finished)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM outbox WHERE state='failed' AND json_extract(result,'$.reason')='destination_changed'`))
	require.Equal(t, 1, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	next, err := s.ClaimRelayBatch(ctx, now)
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	require.Equal(t, old.Generation+1, next.Generation)
}

// TestRelayCounterCrash proves that outbox and counter share rollback and process recovery.
func TestRelayCounterCrash(t *testing.T) {
	if path := os.Getenv("TUNETRAIL_RELAY_CRASH_DB"); path != "" {
		db, err := openExisting(path)
		require.NoError(t, err)
		tx, err := db.Begin()
		require.NoError(t, err)
		_, err = tx.Exec("UPDATE outbox SET state='failed' WHERE profile_id=1")
		require.NoError(t, err)
		os.Exit(81)
	}
	s, path := migratedRelayStoreFixture(t)
	relayReceipt(t, s, 1, "receipt", time.Now())
	resolveOccurrenceFixture(t, s, nil)
	err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE outbox SET state='failed'")
		if err != nil {
			return err
		}
		return errors.New("abort fixture")
	})
	require.ErrorContains(t, err, "abort fixture")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRelayCounterCrash$")
	cmd.Env = append(os.Environ(), "TUNETRAIL_RELAY_CRASH_DB="+path)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "%s", output)
	require.Equal(t, 81, exit.ExitCode(), "%s", output)
	require.Equal(t, 1, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='pending'"))
}

// fillRelayCapacity creates 100,000 genuine open items.
func fillRelayCapacity(t *testing.T, s *Sqlite, now time.Time) {
	t.Helper()
	execSQL(t, s, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<100000)
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin)
		SELECT 1,1,x+1000000,printf('capacity-%06d',x),'listenbrainz_api' FROM n`)
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,
		received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,state,identity_status,event_id,occurrence_id,recording_id,
		resolved_at)
		SELECT l.event_id,1,'source',1,'listenbrainz','1',l.event_id,0,'single',?,?,'second','start',
		'{"artist":"Fixture","title":"Queue"}','fixture','1','accepted','resolved',l.event_id,1,o.recording_id,?
		FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND l.event_id LIKE 'capacity-%'`, now.Unix(), now.Unix(), now.Unix())
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('relay:1',1,'listenbrainz-relay',0)`)
	execSQL(t, s, `INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at,next_attempt_at,format_version)
		SELECT event_id,1,'relay:1',event_id,'listen',event_id,?, ?,1 FROM ingest_events WHERE receipt_id LIKE 'capacity-%'`, now.Unix(), now.Unix())
}

// TestRelayMutationMeasurements times writer operations at full capacity.
func TestRelayMutationMeasurements(t *testing.T) {
	if os.Getenv("TUNETRAIL_RELAY_MEASURE") != "1" {
		t.Skip("opt-in rehearsal")
	}
	for _, operation := range []string{"url", "remove", "profile", "expire"} {
		t.Run(operation, func(t *testing.T) {
			s, _ := migratedRelayStoreFixture(t)
			fillRelayCapacity(t, s, time.Now().UTC())
			start := time.Now()
			var err error
			switch operation {
			case "url":
				err = s.SetProfileRelay(t.Context(), 1, "https://fixture.test/new", "synthetic")
			case "remove":
				err = s.SetProfileRelay(t.Context(), 1, "", "")
			case "profile":
				err = s.DeleteListeningProfile(t.Context(), 1, "One", 100002)
			case "expire":
				_, err = s.ExpireRelayWork(t.Context(), 1, time.Now())
			}
			elapsed := time.Since(start)
			require.NoError(t, err)
			t.Logf("operation=%s elapsed=%s", operation, elapsed)
			if operation == "url" || operation == "remove" {
				require.Zero(t, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
				require.Equal(t, 100000, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='pending'"))
				require.Zero(t, scalar(t, s, `SELECT count(*) FROM outbox o JOIN relay_destinations d USING(profile_id)
					WHERE o.profile_id=1 AND o.relay_generation=d.generation AND o.state IN ('pending','retryable')`))
			}
		})
	}
}

// TestRelayCapacity fills a real queue, then readmits the oldest overflow item after delivery.
func TestRelayCapacity(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	fillRelayCapacity(t, s, now)
	relayReceipt(t, s, 1, "overflow", now.Add(time.Hour))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id='overflow' AND relay_admission_generation IS NOT NULL`))
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, 100000, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE json_extract(result,'$.reason')='queue_capacity'"))
	batch, err := s.ClaimRelayBatch(t.Context(), now.Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, batch.Items, 100)
	require.Equal(t, "capacity-000001", batch.Items[0].ID)
	require.Equal(t, 16, batch.PostBudget)
	_, err = s.FinishRelayBatch(t.Context(), batch, batch.Items[:1], relay.Result{Class: relay.Success, Status: 200}, now.Add(time.Minute), true)
	require.NoError(t, err)
	require.Equal(t, 99999, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	readmission := time.Now()
	_, err = s.ClaimRelayBatch(t.Context(), now.Add(time.Minute))
	require.NoError(t, err)
	t.Logf("readmission_with_claim=%s", time.Since(readmission))
	require.Zero(t, scalar(t, s, "SELECT count(*) FROM outbox WHERE json_extract(result,'$.reason')='queue_capacity'"))
	require.Equal(t, scalar(t, s, "SELECT count(*) FROM outbox WHERE state IN ('pending','retryable')"), scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
}

// TestRelayFullCompletionKeepsClaim proves an accepted HTTP response cannot hide a failed CAS.
func TestRelayFullCompletionKeepsClaim(t *testing.T) {
	s, _ := migratedRelayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC()
	relayReceipt(t, s, 1, "full", now)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	execSQL(t, s, `CREATE TABLE full_fixture (data BLOB);
		CREATE TRIGGER full_relay_cas AFTER UPDATE OF state ON outbox WHEN NEW.state='sent'
		BEGIN INSERT INTO full_fixture VALUES(zeroblob(1048576)); END`)
	limit := scalar(t, s, "PRAGMA page_count")
	execSQL(t, s, fmt.Sprintf("PRAGMA max_page_count=%d", limit))
	finished, err := s.FinishRelayBatch(t.Context(), batch, batch.Items, relay.Result{Class: relay.Success, Status: 200}, now, true)
	require.ErrorContains(t, err, "full")
	require.False(t, finished)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='pending' AND lease_owner=?", batch.Owner))
	require.Equal(t, 1, scalar(t, s, "SELECT open_count FROM relay_destinations WHERE profile_id=1"))
	execSQL(t, s, fmt.Sprintf("PRAGMA max_page_count=%d", limit+1000))
	execSQL(t, s, "DROP TRIGGER full_relay_cas")
	reclaimed, err := s.ClaimRelayBatch(t.Context(), now.Add(relayLease+time.Second))
	require.NoError(t, err)
	require.Len(t, reclaimed.Items, 1)
	require.NotEqual(t, batch.Owner, reclaimed.Owner)
}

// TestRelayTransientPauses combines injected jitter with explicit server waits.
func TestRelayTransientPauses(t *testing.T) {
	for _, caseData := range []struct {
		class            relay.Class
		server, expected time.Duration
	}{
		{relay.Transient, 0, 15 * time.Second},
		{relay.Server, time.Second, 15 * time.Second},
		{relay.RateLimited, time.Minute, time.Minute},
		{relay.TLS, 0, 450 * time.Second},
		{relay.Redirect, 0, 0},
		{relay.Route, 0, 0},
		{relay.PolicyBlocked, 0, 0},
	} {
		t.Run(string(caseData.class), func(t *testing.T) {
			s, _ := relayStoreFixture(t)
			s.relayJitter = func(limit int64) int64 { return limit / 2 }
			now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
			relayReceipt(t, s, 1, "fixture", now)
			resolveOccurrenceFixture(t, s, nil)
			batch, err := s.ClaimRelayBatch(t.Context(), now)
			require.NoError(t, err)
			_, err = s.FinishRelayBatch(t.Context(), batch, batch.Items, relay.Result{Class: caseData.class, ServerWait: caseData.server}, now, false)
			require.NoError(t, err)
			open, until, class, err := s.RelayQueueStatus(t.Context(), 1)
			require.NoError(t, err)
			require.Equal(t, 1, open)
			require.Equal(t, string(caseData.class), class)
			if caseData.expected == 0 {
				require.False(t, until.Valid)
			} else {
				require.True(t, until.Valid)
				require.True(t, now.Add(caseData.expected).Equal(until.Time))
			}
			require.Zero(t, scalar(t, s, "SELECT attempt_count FROM outbox"))
		})
	}
}

// TestRelaySuccessWithoutRateLimitDeadline pauses even without a server hint.
func TestRelaySuccessWithoutRateLimitDeadline(t *testing.T) {
	s, _ := relayStoreFixture(t)
	s.relayJitter = func(limit int64) int64 { return limit / 2 }
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	relayReceipt(t, s, 1, "hintless", now)
	resolveOccurrenceFixture(t, s, nil)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	execSQL(t, s, "UPDATE relay_destinations SET backoff_count=4 WHERE profile_id=1")
	_, err = s.FinishRelayBatch(t.Context(), batch, batch.Items, relay.Result{Class: relay.Success, Status: 200, RemainingZero: true}, now, true)
	require.NoError(t, err)
	require.EqualValues(t, now.Add(15*time.Second).Unix(), scalar(t, s, "SELECT paused_until FROM relay_destinations WHERE profile_id=1"))
	require.Zero(t, scalar(t, s, "SELECT backoff_count FROM relay_destinations WHERE profile_id=1"))
}

// TestRelayInvalidSourceRetiresItem keeps corrupt data out of the claim queue.
func TestRelayInvalidSourceRetiresItem(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Add(time.Minute)
	relayReceipt(t, s, 1, "invalid-source", now)
	resolveOccurrenceFixture(t, s, nil)
	execSQL(t, s, `DROP TRIGGER trg_ingest_snapshot_immutable;
		UPDATE ingest_events SET original_snapshot='{"artist":12}' WHERE receipt_id='invalid-source'`)
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	_, err = s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.ErrorIs(t, err, relay.ErrSourceInvalid)
	require.NoError(t, s.FailRelaySource(t.Context(), batch, batch.Items[0], err))
	_, err = s.FinishRelayBatch(t.Context(), batch, nil, relay.Result{}, now, true)
	require.NoError(t, err)
	empty, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Empty(t, empty.Items)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM outbox WHERE state='failed' AND json_extract(result,'$.reason')='source_invalid'"))
}

// TestRelayInvalidStoredPermissionsPausesDestination distinguishes corruption from database errors.
func TestRelayInvalidStoredPermissionsPausesDestination(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().UTC().Add(time.Minute)
	relayReceipt(t, s, 1, "invalid-config", now)
	resolveOccurrenceFixture(t, s, nil)
	execSQL(t, s, "INSERT INTO relay_allowlist VALUES(1,'relay.test:443','invalid-prefix',0,1,'manual')")
	batch, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	_, _, _, err = s.RelayTarget(t.Context(), batch)
	require.ErrorIs(t, err, relay.ErrConfigInvalid)
	_, err = s.FinishRelayBatch(t.Context(), batch, nil, relay.Result{Class: relay.ConfigInvalid}, now, true)
	require.NoError(t, err)
	empty, err := s.ClaimRelayBatch(t.Context(), now)
	require.NoError(t, err)
	require.Empty(t, empty.Items)
	require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE pause_class='config_invalid' AND paused_until IS NULL"))
}

// TestRelayQueueStatusAbsent distinguishes no destination from an empty configured queue.
func TestRelayQueueStatusAbsent(t *testing.T) {
	s, _ := relayStoreFixture(t)
	_, _, _, err := s.RelayQueueStatus(t.Context(), 999)
	require.ErrorIs(t, err, sql.ErrNoRows)
	count, until, reason, err := s.RelayQueueStatus(t.Context(), 1)
	require.NoError(t, err)
	require.Zero(t, count)
	require.False(t, until.Valid)
	require.Empty(t, reason)
}

// TestRelayIDNAExceptionAuthority matches a saved Unicode exception to the dial authority.
func TestRelayIDNAExceptionAuthority(t *testing.T) {
	want := "xn--bcher-kva.example:443"
	key, err := normalizeRelayHostPort("Bücher.example:443")
	require.NoError(t, err)
	require.Equal(t, want, key)
	url, key, err := canonicalRelay("https://Bücher.example:443/prefix")
	require.NoError(t, err)
	require.Equal(t, want, key)
	require.Equal(t, "https://xn--bcher-kva.example/prefix", url)
}

// TestRelayComposeHostname keeps service aliases usable as relay hosts.
func TestRelayComposeHostname(t *testing.T) {
	raw, authority := "http://multi_scrobbler:9078/x", "multi_scrobbler:9078"
	canonical, key, err := canonicalRelay(raw)
	require.NoError(t, err)
	require.Equal(t, raw, canonical)
	require.Equal(t, authority, key)
	key, err = normalizeRelayHostPort(authority)
	require.NoError(t, err)
	require.Equal(t, authority, key)
}

// TestRelayStartupClearsGlobalDenials verifies that global access only clears matching denials (ISSUE-268).
func TestRelayStartupClearsGlobalDenials(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	cases := []struct {
		pause string
		keep  bool
	}{
		{"disabled", true},
		{"policy_blocked:private_network_not_allowed:loopback", false},
		{"policy_blocked:private_network_not_allowed:link_local", false},
		{"policy_blocked:seed_skipped_non_admin:reserved", true},
		{"policy_blocked:seed_skipped_resolves_forbidden:metadata", true},
		{"policy_blocked:private_network_not_allowed:rfc1918", false},
		{"policy_blocked:http_not_allowed:", false},
	}
	for i, tc := range cases {
		id := i + 1
		testfixtures.Profile(t, s, id, fmt.Sprintf("profile%d", id), fmt.Sprintf("Profile %d", id), 0)
		execSQL(t, s, "INSERT INTO relay_destinations(profile_id,pause_class) VALUES(?,?)", id, tc.pause)
	}
	require.NoError(t, s.activateRelayDelivery(t.Context(), true, true))
	for i, tc := range cases {
		want := 0
		if tc.keep {
			want = 1
		}
		require.Equal(t, want, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=? AND pause_class=?", i+1, tc.pause), tc.pause)
		require.Equal(t, 1-want, scalar(t, s, "SELECT count(*) FROM relay_destinations WHERE profile_id=? AND pause_class IS NULL", i+1), tc.pause)
	}
}
