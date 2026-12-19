package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// insertReceipt keeps every test envelope independent of musical identities.
func insertReceipt(t *testing.T, s *Sqlite, id string) {
	t.Helper()
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version) VALUES(?,1,'source',1,'test','1','batch',0,'submit',0,'second','start','{}','digest','1')`, id)
}

// TestIngestConstraints exercises trusted keys, scope, immutable observations and the link guards.
func TestIngestConstraints(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	testfixtures.Profile(t, s, 2, "two", "Two", 0)
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0),('other',2,'test',0)`)
	insertReceipt(t, s, "receipt")
	require.Zero(t, scalar(t, s, `SELECT diagnostic_enabled FROM integrations WHERE id='source'`))
	for _, q := range []string{
		`UPDATE ingest_events SET source_instance_id='other'`,
		`UPDATE ingest_events SET external_id_trusted=1`,
		`UPDATE ingest_events SET client_idempotency_key='key'`,
		`UPDATE ingest_events SET file_digest='bad'`,
		`UPDATE ingest_events SET event_id='track-1-at-second-1'`,
		`UPDATE ingest_events SET occurrence_id=1`, `UPDATE ingest_events SET recording_id=1`,
		`UPDATE ingest_events SET state='accepted'`,
		`UPDATE ingest_events SET original_snapshot='{"title":"changed"}'`,
		`INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at) VALUES('o',1,'source','future','listen','key',0)`,
		`INSERT INTO ingest_revisions VALUES(2,'receipt',1,'user','review','["conflict"]','{}','1',0)`,
	} {
		_, err := s.db.Exec(q)
		require.Error(t, err, q)
	}
	// Missing optional keys allow indistinguishable receipts, never collapsing by second.
	insertReceipt(t, s, "second")
	execSQL(t, s, `UPDATE ingest_events SET external_id_trusted=1,external_namespace='test:v1',external_event_id='e' WHERE receipt_id='receipt'`)
	_, err := s.db.Exec(`UPDATE ingest_events SET external_id_trusted=1,external_namespace='test:v1',external_event_id='e' WHERE receipt_id='second'`)
	require.Error(t, err)
	execSQL(t, s, `UPDATE ingest_events SET client_idempotency_key='k',batch_digest='b' WHERE receipt_id='receipt'`)
	_, err = s.db.Exec(`UPDATE ingest_events SET client_idempotency_key='k',batch_digest='b' WHERE receipt_id='second'`)
	require.Error(t, err)
	execSQL(t, s, `UPDATE ingest_events SET file_digest=printf('%064d',0),file_format='test',format_version='1' WHERE receipt_id='receipt'`)
	_, err = s.db.Exec(`UPDATE ingest_events SET file_digest=printf('%064d',0),file_format='test',format_version='1' WHERE receipt_id='second'`)
	require.Error(t, err)
	execSQL(t, s, `UPDATE ingest_events SET item_ordinal=1,file_digest=printf('%064d',0),file_format='test',format_version='1' WHERE receipt_id='second'`)
	execSQL(t, s, `INSERT INTO ingest_observations(id,profile_id,receipt_id,schema_version,snapshot_digest,digest_version,original_snapshot,received_at) VALUES('v',1,'receipt',1,'variant','1','{}',0)`)
	_, err = s.db.Exec(`UPDATE ingest_observations SET original_snapshot='{"changed":true}'`)
	require.Error(t, err)
	_, err = s.db.Exec(`DELETE FROM integrations WHERE id='source'`)
	require.Error(t, err)
	execSQL(t, s, `UPDATE integrations SET revoked_at=1,token_ref=NULL WHERE id='source'`)
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM ingest_events`))
	// Removing a profile removes all its receipt keys, including dependent variants.
	execSQL(t, s, `DELETE FROM listening_profiles WHERE id=1`)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM ingest_events`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM ingest_observations`))
	require.NoError(t, checkIntegrity(s.db))
}

// TestBootstrapIncompleteIngestSchema catches removed tables, constraints, queue indexes and guards.
func TestBootstrapIncompleteIngestSchema(t *testing.T) {
	for _, damage := range []string{`DROP TABLE ingest_observations`, `DROP INDEX idx_ingest_external_key`, `DROP TRIGGER trg_outbox_active_insert`, `ALTER TABLE integrations ADD COLUMN unexpected TEXT`,
		// Structures removed by the receipt cleanup must not come back (ISSUE-203).
		`CREATE TABLE relay_delivery_gate(id INTEGER PRIMARY KEY,policy TEXT)`, `CREATE TABLE relay_sent_archive(profile_id INTEGER)`,
		`CREATE TABLE outbox_details(id INTEGER PRIMARY KEY)`, `CREATE TABLE ingest_event_details(id INTEGER PRIMARY KEY)`,
		`ALTER TABLE ingest_events ADD COLUMN mode TEXT`, `ALTER TABLE listens ADD COLUMN review_distinct INTEGER`,
		`DROP TABLE account_tokens`} {
		t.Run(damage, func(t *testing.T) {
			dir := t.TempDir()
			path, err := bootstrap(dir, true)
			require.NoError(t, err)
			conn, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			_, err = conn.Exec(damage)
			require.NoError(t, err)
			require.NoError(t, conn.Close())
			_, err = bootstrap(dir, true)
			require.Error(t, err)
			require.Regexp(t, fmt.Sprintf("incompatible (v%d|identity) schema", currentSchemaVersion), err.Error())
		})
	}
}

// TestIngestConcurrentTrustedReceipt relies on SQLite constraints across connections,
// not a process-local mutex, to admit exactly one live trusted receipt key.
func TestIngestConcurrentTrustedReceipt(t *testing.T) {
	s, _, path := migrationDB(t, currentSchemaVersion)
	execSQL(t, s, `PRAGMA busy_timeout=5000`)
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0)`)
	other, err := openExisting(path)
	require.NoError(t, err)
	defer other.Close()
	ready := make(chan struct{})
	results := make(chan error, 2)
	for i, conn := range []*sql.DB{s.db, other} {
		go func(id int, conn *sql.DB) {
			<-ready
			_, err := conn.Exec(`INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,external_id_trusted,external_namespace,external_event_id) VALUES(?,1,'source',1,'test','1','batch',0,'submit',0,'second','start','{}','digest','1',1,'test:v1','event')`, fmt.Sprint(id))
			results <- err
		}(i, conn)
	}
	close(ready)
	failures := 0
	for range 2 {
		if err := <-results; err != nil {
			failures++
			require.ErrorContains(t, err, "UNIQUE constraint failed")
		}
	}
	require.Equal(t, 1, failures)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM ingest_events`))
}

// TestObservationRetention expires only closed variants not needed by the current decision,
// at the exact cutoff and never while the receipt is open or leased.
func TestObservationRetention(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0)`)
	insertReceipt(t, s, "receipt")
	ctx := context.Background()
	now := time.Unix(2000000000, 0)
	cutoff := now.Unix() - 90*86400
	execSQL(t, s, `UPDATE ingest_events SET state='invalid',identity_status='invalid',stored_reason_codes='["invalid"]',stored_rule_version='1',resolved_at=1`)
	execSQL(t, s, `INSERT INTO ingest_observations(id,profile_id,receipt_id,schema_version,snapshot_digest,digest_version,original_snapshot,received_at,closed_at,protected) VALUES
		('expired',1,'receipt',1,'expired','1','{}',0,?,0),('boundary',1,'receipt',1,'boundary','1','{}',0,?,0),('recent',1,'receipt',1,'recent','1','{}',0,?,0),
		('protected',1,'receipt',1,'protected','1','{}',0,?,1),('open',1,'receipt',1,'open','1','{}',0,NULL,0)`, cutoff-1, cutoff, cutoff+1, cutoff)
	purge := func(limit int) int64 {
		t.Helper()
		count, err := s.PurgeClosedIngestDetails(ctx, now, limit)
		require.NoError(t, err)
		return count
	}
	// Reopening and active leases prevent expiry.
	execSQL(t, s, `UPDATE ingest_events SET state='pending_identity'`)
	require.Zero(t, purge(500))
	execSQL(t, s, `UPDATE ingest_events SET state='invalid',lease_owner='worker',lease_until=?`, now.Unix()+1)
	require.Zero(t, purge(500))
	execSQL(t, s, `UPDATE ingest_events SET lease_owner=NULL,lease_until=NULL`)
	require.EqualValues(t, 1, purge(1))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE id='expired'`))
	require.EqualValues(t, 1, purge(500))
	require.Zero(t, purge(500))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE id IN ('recent','protected','open')`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE original_snapshot='{}' AND evidence='{}'`))
	for _, limit := range []int{0, 501} {
		_, err := s.PurgeClosedIngestDetails(ctx, now, limit)
		require.Error(t, err, limit)
	}
}

// TestBootstrapKoitoV2WithoutUpstreamIndexes converts a Koito v2 database created
// before upstream PR #257 (no idx_artist_aliases_artist_id nor
// idx_listens_track_id_listened_at) straight to v4 without losing listens.
func TestBootstrapKoitoV2WithoutUpstreamIndexes(t *testing.T) {
	dir, _ := legacyFixture(t)
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "koito.db"))
	require.NoError(t, err)
	_, err = legacy.Exec(`DROP INDEX idx_artist_aliases_artist_id; DROP INDEX idx_listens_track_id_listened_at`)
	require.NoError(t, err)
	columns := []string{"track_id", "listened_at", "client"}
	before := digestTable(t, legacy, "listens", columns)
	require.NoError(t, legacy.Close())
	path, err := bootstrap(dir, true)
	require.NoError(t, err)
	conn, err := openExisting(path)
	require.NoError(t, err)
	defer conn.Close()
	version, err := schemaVersion(conn)
	require.NoError(t, err)
	require.Equal(t, currentSchemaVersion, version)
	for _, name := range []string{"idx_artist_aliases_artist_id", "idx_listens_track_id_listened_at"} {
		var found string
		require.NoError(t, conn.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&found))
	}
	var listens int
	require.NoError(t, conn.QueryRow(`SELECT COUNT(*) FROM listens`).Scan(&listens))
	require.Equal(t, 200, listens)
	require.Equal(t, before, digestTable(t, conn, "listens", columns))
	require.Equal(t, 200, scalar(t, &Sqlite{db: conn}, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.NoError(t, checkDatabase(conn))
	verifyOccurrenceUpgrade(t, &Sqlite{db: conn}, 200)
}

// verifyOccurrenceUpgrade proves that an existing profile accepts new occurrence history.
func verifyOccurrenceUpgrade(t *testing.T, store *Sqlite, before int) {
	t.Helper()
	ctx := t.Context()
	enabled, err := ingestReviewEnabled(ctx, store.db, 1)
	require.NoError(t, err)
	require.True(t, enabled)
	require.NoError(t, store.ActivateRelayDelivery(ctx))
	results, err := store.AdmitOccurrence(ctx, ingest.Batch{
		ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(),
		Items: []ingest.Item{{ListenedAt: time.Unix(1780000000, 0),
			Snapshot: ingest.Snapshot{Artist: "Synthetic upgrade artist", Title: "Synthetic upgrade track"}}},
	})
	require.NoError(t, err)
	require.Len(t, results, 1)
	found, err := store.ResolveNextIngest(ctx, nil)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, before+1, scalar(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`))
}
