package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// seedIdentityHistory builds two profiles that share a catalog, with listens at the same instant.
func seedIdentityHistory(t *testing.T, s *Sqlite) {
	t.Helper()
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	testfixtures.Profile(t, s, 2, "two", "Two", 0)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES(70,1,100);
		INSERT INTO track_aliases VALUES (1,'Intro','Canonical',1),(70,'Intro','Canonical',1),(70,'Opening','Import',0);
		INSERT INTO artist_tracks VALUES(1,1,1),(1,70,1);
		INSERT INTO listens(profile_id,track_id,listened_at,user_id,client)
		VALUES (1,1,42,NULL,'client-a'),(1,70,42,1,'client-b'),(2,1,42,2,'client-c');
		INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0)`)
}

// TestRecordingIdentityBridge exercises the guards between tracks, occurrences and listens, and catalog
// mutations over that bridge.
func TestRecordingIdentityBridge(t *testing.T) {
	ctx := context.Background()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	for query, guard := range map[string]string{
		`INSERT INTO occurrences(recording_id,release_id) SELECT id,1 FROM recordings LIMIT 1`:             "title without a release",
		`INSERT INTO occurrences(id,recording_id,legacy_track_id) SELECT 71,id,71 FROM recordings LIMIT 1`: "matching track",
		`UPDATE tracks SET rowid=2 WHERE id=1`:                                                             "Legacy track IDs are immutable",
		`UPDATE listens SET event_id='renamed'`:                                                            "Event IDs are immutable",
		`UPDATE listens SET origin='manual'`:                                                               "Listen origin is immutable",
		`INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,1,100,'native')`:             "CHECK constraint failed",
		`INSERT INTO ingest_revisions VALUES(1,'missing',1,'fixture','review','["fixture"]','{}','1',0)`:   "Receipt revision requires an active receipt",
		`INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at)
		SELECT 'o',1,'source',event_id,'listen','key',0 FROM listens WHERE rowid=1`: "Outbox intent requires an accepted active receipt",
	} {
		_, err := s.db.Exec(query)
		require.ErrorContains(t, err, guard, query)
	}

	execSQL(t, s, `INSERT INTO releases(id) VALUES(2);
		INSERT INTO tracks(id,release_id) VALUES(100,2);
		UPDATE tracks SET musicbrainz_id='32dd4768-7460-4a4e-aee7-e2dfc87299d3' WHERE id=100;
		UPDATE tracks SET release_id=1 WHERE id=100`)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences o JOIN recordings r ON r.id=o.recording_id
		WHERE o.id=100 AND o.release_id=1 AND r.musicbrainz_id IS NOT NULL`))
	require.NoError(t, s.MergeTracks(ctx, 70, 1))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE id=70`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND track_id IN (1,70)`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2 AND track_id=1`))
	require.NoError(t, s.UndoTrackMerge(ctx, 70, 1))
	execSQL(t, s, `DELETE FROM releases`)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM recordings`))
	require.NoError(t, checkDatabase(s.db))
	execSQL(t, s, `CREATE INDEX unrelated_artist_image ON artists(image)`)
	require.NoError(t, checkDatabase(s.db))
	execSQL(t, s, `CREATE INDEX unexpected_listens_client ON listens(client)`)
	require.ErrorContains(t, checkDatabase(s.db), "unexpected index unexpected_listens_client")
}

// TestRecordingIdentityExactDeletion removes a listen together with everything that depends on it, and
// nothing else; the same source keys can then be admitted again for a new listen.
func TestRecordingIdentityExactDeletion(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	execSQL(t, s, `INSERT INTO occurrences(recording_id,presented_title) SELECT recording_id,'Standalone' FROM occurrences WHERE id=1;
		INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,42,'survives');
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES(1,1,43,'removed','listenbrainz_api')`)
	insertReceipt(t, s, "first")
	execSQL(t, s, `UPDATE ingest_events SET source_type='listenbrainz',external_id_trusted=1,external_namespace='fixture',
		external_event_id='stable',client_idempotency_key='client-key',batch_digest='batch' WHERE receipt_id='first'`)
	execSQL(t, s, `UPDATE ingest_events SET state='accepted',identity_status='resolved',resolution_version=1,event_id='removed',
		(occurrence_id,recording_id)=(SELECT o.id,o.recording_id FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.event_id='removed')
		WHERE receipt_id='first';
		INSERT INTO ingest_observations(id,profile_id,receipt_id,schema_version,snapshot_digest,digest_version,original_snapshot,received_at)
			VALUES('variant',1,'first',1,'alternate','1','{}',0);
		INSERT INTO ingest_revisions VALUES(1,'first',1,'fixture','different','["fixture"]','{}','1',0);
		INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at) VALUES('o',1,'source','removed','listen','key',0)`)
	tx, err := s.db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(`DELETE FROM listens WHERE profile_id=1 AND event_id='removed'`)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id='first'`))
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND event_id='removed'`)
	for _, table := range []string{"ingest_events", "ingest_observations", "ingest_revisions", "outbox"} {
		require.Zero(t, scalar(t, s, "SELECT count(*) FROM "+table), table)
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE event_id='survives'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM integrations WHERE id='source'`))
	// The keys of the removed receipt are free again.
	insertReceipt(t, s, "reimport")
	execSQL(t, s, `UPDATE ingest_events SET source_type='listenbrainz',external_id_trusted=1,external_namespace='fixture',
		external_event_id='stable',client_idempotency_key='client-key',batch_digest='batch' WHERE receipt_id='reimport'`)
	execSQL(t, s, `DELETE FROM releases WHERE id=1`)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE legacy_track_id IS NULL AND release_id IS NULL`))
	require.NoError(t, checkIntegrity(s.db))
}

// TestRecordingIdentityCursor pages listens of one instant by event ID, past a deleted anchor.
func TestRecordingIdentityCursor(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES
			(1,1,41,'a'),(1,1,41,'b'),(2,1,41,'other'),(1,1,41,'c')`)
	var anchor string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 ORDER BY listened_at,event_id LIMIT 1`).Scan(&anchor))
	require.Equal(t, "a", anchor)
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND event_id=?`, anchor)
	var next string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens
		WHERE profile_id=1 AND (listened_at,event_id)>(41,?)
		ORDER BY listened_at,event_id LIMIT 1`, anchor).Scan(&next))
	require.Equal(t, "b", next)
}

// TestRecordingIdentityAllocator verifies that ordinary writes never reuse deleted occurrence IDs.
func TestRecordingIdentityAllocator(t *testing.T) {
	ctx := context.Background()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	execSQL(t, s, `DELETE FROM tracks WHERE id=70;
		INSERT INTO occurrences(recording_id,presented_title) SELECT recording_id,'Independent track' FROM occurrences WHERE id=1`)
	independent := scalar(t, s, `SELECT id FROM occurrences WHERE legacy_track_id IS NULL`)
	require.Greater(t, independent, 70)
	_, err := s.db.Exec(`INSERT INTO tracks(id,release_id) VALUES(?,1)`, independent)
	require.ErrorContains(t, err, "Occurrence ID already exists")
	track, err := s.SaveTrack(ctx, db.SaveTrackOpts{AlbumID: 1, ArtistIDs: []int32{1}, Title: "New track"})
	require.NoError(t, err)
	require.Greater(t, int(track.ID), independent)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,?,90)`, track.ID)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id
		WHERE l.listened_at=90 AND o.legacy_track_id=?`, track.ID))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id IN (70,?)`, independent))
}

// TestRecordingIdentityPreflight refuses custom objects on identity tables before any later upgrade and
// tolerates unrelated ones.
func TestRecordingIdentityPreflight(t *testing.T) {
	dir := t.TempDir()
	path, err := bootstrap(dir, true)
	require.NoError(t, err)
	s := reopen(t, nil, path)
	execSQL(t, s, `CREATE INDEX unrelated_artist_image ON artists(image)`)
	require.NoError(t, s.db.Close())
	_, err = bootstrap(dir, false)
	require.NoError(t, err)
	s = reopen(t, nil, path)
	execSQL(t, s, `CREATE INDEX unexpected_listens_client ON listens(client)`)
	require.NoError(t, s.db.Close())
	_, err = bootstrap(dir, false)
	require.ErrorContains(t, err, "unexpected index unexpected_listens_client")
}
