package sqlite

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// tableColumns lists stored and generated columns in declaration order.
func tableColumns(t *testing.T, s *Sqlite, table string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT name FROM pragma_table_xinfo(?) ORDER BY cid`, table)
	require.NoError(t, err)
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		columns = append(columns, name)
	}
	require.NoError(t, rows.Err())
	return columns
}

// TestBootstrapV2KeepsListensPerProfile covers the whole jump from a Koito v2 database.
func TestBootstrapV2KeepsListensPerProfile(t *testing.T) {
	store, _, source := migrationDB(t, 2)
	execSQL(t, store, `INSERT INTO users(id,username,role,password) VALUES(1,'first','admin',x'00'),(2,'second','user',x'00')`)
	seedMusic(t, store)
	for n := range 300 {
		execSQL(t, store, `INSERT INTO listens(track_id,listened_at,user_id,client) VALUES(1,?,?,?)`,
			1700000000+n, 1+n%3/2, fmt.Sprintf("player-%d", n%5))
	}
	perUser := func(query string, user int) (int, [32]byte) {
		return scalar(t, store, `SELECT count(*) FROM listens WHERE user_id=?`, user),
			queryDigest(t, store.db, fmt.Sprintf(query, user))
	}
	firstCount, first := perUser(`SELECT track_id,listened_at,client FROM listens WHERE user_id=%d ORDER BY listened_at`, 1)
	secondCount, second := perUser(`SELECT track_id,listened_at,client FROM listens WHERE user_id=%d ORDER BY listened_at`, 2)
	require.Equal(t, []int{200, 100}, []int{firstCount, secondCount})
	// The v2 catalog and accounts keep their legacy columns through the whole jump.
	catalog := []string{
		`SELECT id,musicbrainz_id,image FROM artists ORDER BY id`, `SELECT id,musicbrainz_id,image FROM releases ORDER BY id`,
		`SELECT id,release_id,musicbrainz_id,duration FROM tracks ORDER BY id`,
		`SELECT artist_id,alias,source,is_primary FROM artist_aliases ORDER BY artist_id,alias`,
		`SELECT artist_id,release_id,is_primary FROM artist_releases ORDER BY artist_id,release_id`,
		`SELECT id,username,role,password FROM users ORDER BY id`,
	}
	var catalogBefore [][32]byte
	for _, query := range catalog {
		catalogBefore = append(catalogBefore, queryDigest(t, store.db, query))
	}

	path, err := bootstrap(filepath.Dir(source), false)
	require.NoError(t, err)
	db, err := openExisting(path)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, checkDatabase(db))
	upgraded := &Sqlite{db: db}
	for user, want := range map[int]struct {
		count  int
		digest [32]byte
	}{1: {firstCount, first}, 2: {secondCount, second}} {
		join := fmt.Sprintf(`FROM listens l JOIN listening_profiles p ON p.id=l.profile_id WHERE p.user_id=%d`, user)
		require.Equal(t, want.count, scalar(t, upgraded, `SELECT count(*) `+join))
		require.Equal(t, want.digest, queryDigest(t, db, `SELECT l.track_id,l.listened_at,l.client `+join+` ORDER BY l.listened_at`))
	}
	require.Zero(t, scalar(t, upgraded, `SELECT count(*) FROM ingest_events`))
	for n, query := range catalog {
		require.Equal(t, catalogBefore[n], queryDigest(t, db, query), query)
	}
	require.Equal(t, 1, scalar(t, upgraded, `PRAGMA foreign_keys`))
	version, err := schemaVersion(db)
	require.NoError(t, err)
	require.Equal(t, currentSchemaVersion, version)
}

// TestReceiptGuardsAtCurrentSchema exercises the guards rewritten without the legacy columns,
// which now cover every receipt.
func TestReceiptGuardsAtCurrentSchema(t *testing.T) {
	s, _ := relayStoreFixture(t)
	now := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	relayReceipt(t, s, 1, "linked", now)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, "linked", "accepted")
	relayReceipt(t, s, 1, "open", now.Add(time.Hour))
	// An open receipt that is not waiting for a duplicate decision stays out of the review queue.
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Zero(t, health.ReviewCount)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(700);
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES(1,1,5,'bare','listenbrainz_api')`)
	var event string
	var occurrence int
	require.NoError(t, s.db.QueryRow(`SELECT event_id,occurrence_id FROM ingest_events WHERE receipt_id='linked'`).Scan(&event, &occurrence))
	const outbox = `INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at)
		VALUES(?1,1,'relay:1',?2,?1,?1,0)`
	const duplicate = `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
		operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,state,identity_status,event_id,occurrence_id,recording_id)
		SELECT ?,profile_id,source_instance_id,1,source_type,'1','guard',0,'single',0,'second','start','{}','digest','1','duplicate','resolved',event_id,occurrence_id,%s
		FROM ingest_events WHERE receipt_id='linked'`

	for _, tc := range []struct {
		name, guard, query string
		args               []any
	}{
		{"revision without receipt", "Receipt revision requires an active receipt",
			`INSERT INTO ingest_revisions VALUES(1,'missing',1,'user','review','["fixture"]','{}','1',0)`, nil},
		{"delivery without accepted receipt", "Outbox intent requires an accepted active receipt", outbox, []any{"bare-delivery", "bare"}},
		{"inconsistent link on insert", "Inconsistent resolved ingest link", fmt.Sprintf(duplicate, "700"), []any{"wrong-recording"}},
		{"inconsistent link on update", "Inconsistent resolved ingest link",
			`UPDATE ingest_events SET state='duplicate',identity_status='resolved',resolution_version=1,event_id='bare' WHERE receipt_id='open'`, nil},
		{"decision without newer version", "Ingest decision requires a newer resolution version",
			`UPDATE ingest_events SET duplicate_decision='review' WHERE receipt_id='linked'`, nil},
		{"moving a resolved listen", "Cannot move an occurrence-resolved listen",
			`UPDATE listens SET track_id=70 WHERE event_id=?`, []any{event}},
		{"moving a linked release", "Cannot move release of a linked occurrence",
			`UPDATE occurrences SET release_id=2 WHERE id=?`, []any{occurrence}},
		{"reassigning a linked recording", "Cannot reassign a linked occurrence recording",
			`UPDATE occurrences SET recording_id=700 WHERE id=?`, []any{occurrence}},
	} {
		if tc.name == "moving a linked release" {
			// A second release lets the guard, rather than a missing parent, reject the move.
			execSQL(t, s, `INSERT INTO releases(id) VALUES(2)`)
		}
		_, err := s.db.Exec(tc.query, tc.args...)
		require.ErrorContains(t, err, tc.guard, tc.name)
	}
	// The same writes pass when the receipt supports them.
	execSQL(t, s, fmt.Sprintf(duplicate, "recording_id"), "consistent")
	execSQL(t, s, `DELETE FROM outbox`)
	execSQL(t, s, outbox, "accepted-delivery", event)
	execSQL(t, s, `UPDATE listens SET track_id=70 WHERE event_id='bare'`)

	for index, query := range map[string]string{
		"idx_ingest_active_queue": `SELECT receipt_id FROM ingest_events WHERE state NOT IN ('invalid','accepted','duplicate')
			AND state='pending_duplicate' ORDER BY next_attempt_at,received_at`,
		"idx_ingest_health_review":  `SELECT receipt_id FROM ingest_events WHERE profile_id=1 AND ` + reviewQueueScope + ` ORDER BY received_at DESC,receipt_id DESC`,
		"idx_ingest_resolver_queue": `SELECT receipt_id FROM ingest_events INDEXED BY idx_ingest_resolver_queue WHERE parked_at IS NULL AND state IN ('received','retryable') ORDER BY received_at,receipt_id`,
	} {
		require.Contains(t, enrichmentQueryPlan(t, s, query), index)
	}
}
