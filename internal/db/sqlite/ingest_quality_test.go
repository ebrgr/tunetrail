package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// qualityFixture builds profiles with one integration each for direct receipt inserts.
func qualityFixture(t *testing.T, profiles ...int32) *Sqlite {
	t.Helper()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	for _, id := range profiles {
		testfixtures.Profile(t, s, int(id), "profile-"+string(rune('0'+id)), "Profile", 0)
		execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at)
			VALUES(?1,?2,'listenbrainz',0)`, "quality:"+string(rune('0'+id)), id)
	}
	seedMusic(t, s)
	return s
}

// qualityReceipt inserts one receipt row with the minimal required fields (ISSUE-097).
func qualityReceipt(t *testing.T, s *Sqlite, id string, profile int32, sourceInstance, sourceType, precision string, receivedAt, listenedAt int64, client string) {
	t.Helper()
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,
		adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,
		original_snapshot,snapshot_digest,digest_version)
		VALUES(?1,?2,?3,1,?4,'1',?1,0,'single',?5,NULLIF(?6,0),?7,'start',
		json_object('client',?8),'fixture','1')`,
		id, profile, sourceInstance, sourceType, receivedAt, listenedAt, precision, client)
}

// qualityDuplicateReceipt inserts a decided duplicate linked to an existing listen of the profile,
// satisfying the resolved-link trigger (ISSUE-097).
func qualityDuplicateReceipt(t *testing.T, s *Sqlite, id string, profile int32, receivedAt, listenedAt int64) {
	t.Helper()
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,
		adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,
		original_snapshot,snapshot_digest,digest_version,state,identity_status,duplicate_decision,
		stored_reason_codes,stored_rule_version,stored_evidence,resolved_at,event_id,occurrence_id,recording_id)
		SELECT ?1,l.profile_id,?2,1,'listenbrainz','1',?1,0,'single',?3,?4,'second','start',
		json_object('client','fixture'),'fixture','1','duplicate','resolved','same',
		json_array('same_source_event'),'duplicate-v1','{}',?3+1,l.event_id,l.track_id,o.recording_id
		FROM listens l JOIN occurrences o ON o.id=l.track_id
		WHERE l.profile_id=?5 AND l.event_id=?6`,
		id, "quality:"+string(rune('0'+profile)), receivedAt, listenedAt, profile, "anchor-"+string(rune('0'+profile)))
}

// TestIngestQualityEmptyHistory returns zeros and empty lists for a profile without any data.
func TestIngestQualityEmptyHistory(t *testing.T) {
	s := qualityFixture(t, 1)
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Zero(t, health.Quality.TotalListens)
	require.Zero(t, health.Quality.MissingPlayed)
	require.Zero(t, health.Quality.MissingAll)
	require.Zero(t, health.Quality.EstimatedTimes)
	require.Zero(t, health.Quality.FutureTimes)
	require.Zero(t, health.Quality.DuplicateReceipts)
	require.Zero(t, health.Quality.StaleSources)
	require.Zero(t, health.Quality.LargestGapDays)
	require.Empty(t, health.Quality.DuplicateBySource)
	require.Empty(t, health.Quality.StaleSourceList)
	require.Empty(t, health.Quality.SuspiciousExamples)
	require.Empty(t, health.Quality.DuplicateExamples)
}

// TestIngestQualityDurations separates measured play time, catalog estimates and missing durations.
func TestIngestQualityDurations(t *testing.T) {
	s := qualityFixture(t, 1)
	execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES(2,1,0)`)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin,duration_played) VALUES
		(1,1,1700000000,'measured','listenbrainz_api',120),
		(1,1,1700000100,'estimate','listenbrainz_api',NULL),
		(1,2,1700000200,'missing','listenbrainz_api',NULL)`)
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, health.Quality.TotalListens)
	require.EqualValues(t, 2, health.Quality.MissingPlayed)
	require.EqualValues(t, 1, health.Quality.MissingAll)
}

// TestIngestQualitySuspiciousTimes counts estimated and future receipt times with bounded examples.
func TestIngestQualitySuspiciousTimes(t *testing.T) {
	s := qualityFixture(t, 1)
	// Seven suspicious receipts: only the latest five appear as examples.
	for n := 1; n <= 7; n++ {
		qualityReceipt(t, s, "suspicious-"+string(rune('0'+n)), 1, "quality:1", "listenbrainz", "estimated", int64(2000+n), 0, "client-"+string(rune('0'+n)))
	}
	// One receipt claims a time two days ahead of its arrival.
	qualityReceipt(t, s, "future-receipt", 1, "quality:1", "listenbrainz", "second", 3000, 3000+2*86400, "future-client")
	// Enrichment receipts never count.
	qualityReceipt(t, s, "enrichment-receipt", 1, "quality:1", "enrichment-history", "estimated", 4000, 0, "enrichment-client")
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 7, health.Quality.EstimatedTimes, "enrichment history stays out")
	require.EqualValues(t, 1, health.Quality.FutureTimes)
	require.Len(t, health.Quality.SuspiciousExamples, qualityExampleLimit)
	require.Equal(t, int64(3000), health.Quality.SuspiciousExamples[0].Received.Unix(), "newest receipt first")
	require.Equal(t, "second", health.Quality.SuspiciousExamples[0].Precision)
}

// TestIngestQualityDuplicates counts decided duplicates with a bounded per-source breakdown.
func TestIngestQualityDuplicates(t *testing.T) {
	s := qualityFixture(t, 1)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES
		(1,1,1700000000,'anchor-1','listenbrainz_api')`)
	for _, id := range []string{"duplicate-a", "duplicate-b", "duplicate-c"} {
		qualityDuplicateReceipt(t, s, id, 1, 5000, 1700000000)
	}
	// File duplicates count under their format name.
	for n, id := range []string{"duplicate-file-1", "duplicate-file-2"} {
		execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,
			adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,
			original_snapshot,snapshot_digest,digest_version,file_digest,file_format,format_version,state,
			identity_status,duplicate_decision,stored_reason_codes,stored_rule_version,stored_evidence,resolved_at,
			event_id,occurrence_id,recording_id)
			SELECT ?1,l.profile_id,'quality:1',1,'file','1',?1,0,'single',5000,1700000100,'second','start',
			json_object('client','fixture'),'fixture','1',printf('%064d',?2),'spotify','1','duplicate',
			'resolved','same',json_array('same_source_event'),'duplicate-v1','{}',5001,l.event_id,l.track_id,o.recording_id
			FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND l.event_id='anchor-1'`,
			id, n+1)
	}
	// Pending reviews stay in their own section and never inflate the duplicate total.
	qualityReceipt(t, s, "pending-review", 1, "quality:1", "listenbrainz", "second", 6000, 1700000200, "pending-client")
	execSQL(t, s, `UPDATE ingest_events SET state='pending_duplicate',duplicate_decision='review' WHERE receipt_id='pending-review'`)
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 5, health.Quality.DuplicateReceipts)
	require.Len(t, health.Quality.DuplicateBySource, 2)
	require.Equal(t, "listenbrainz", health.Quality.DuplicateBySource[0].Source)
	require.EqualValues(t, 3, health.Quality.DuplicateBySource[0].Count)
	require.Equal(t, "spotify", health.Quality.DuplicateBySource[1].Source)
	require.EqualValues(t, 2, health.Quality.DuplicateBySource[1].Count)
	require.Len(t, health.Quality.DuplicateExamples, qualityExampleLimit)
}

// TestIngestQualityGaps counts quiet sources and the longest dated stretch, without alarming
// on short, ordinary breaks.
func TestIngestQualityGaps(t *testing.T) {
	s := qualityFixture(t, 1, 2)
	now := time.Now().Unix()
	// Profile 1: two quiet sources (13 and 10 days old) and one active source.
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('quiet:1',1,'listenbrainz',0)`)
	qualityReceipt(t, s, "quiet-old", 1, "quiet:1", "listenbrainz", "second", now-13*86400, 1700000000, "quiet-old-client")
	qualityReceipt(t, s, "quiet-new", 1, "quiet:1", "listenbrainz", "second", now-10*86400, 1700000100, "quiet-new-client")
	qualityReceipt(t, s, "active-receipt", 1, "quality:1", "listenbrainz", "second", now, 1700000200, "active-client")
	// A one-off file import and the internal enrichment history are never "quiet sources".
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('file:1',1,'file',0),('history:1',1,'enrichment-history',0)`)
	qualityReceipt(t, s, "old-file", 1, "file:1", "file", "second", now-30*86400, 1700000300, "file-client")
	qualityReceipt(t, s, "old-history", 1, "history:1", "enrichment-history", "second", now-30*86400, 1700000400, "history-client")
	// Profile 1 history: the largest dated stretch is 20 days.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES
		(1,1,1700000000,'gap-start','listenbrainz_api'),
		(1,1,1700000000+10*86400,'gap-middle','listenbrainz_api'),
		(1,1,1700000000+30*86400,'gap-end','listenbrainz_api')`)
	// Profile 2: only a three-day stretch, below the conservative threshold.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES
		(2,1,1700000000,'short-start','listenbrainz_api'),
		(2,1,1700000000+3*86400,'short-end','listenbrainz_api')`)

	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, health.Quality.StaleSources)
	require.Len(t, health.Quality.StaleSourceList, 2)
	require.Equal(t, "quiet:1", health.Quality.StaleSourceList[0].Integration, "oldest quiet source first")
	require.Equal(t, now-13*86400, health.Quality.StaleSourceList[0].Received.Unix())
	require.EqualValues(t, 20, health.Quality.LargestGapDays)

	other, err := s.IngestHealth(t.Context(), 2)
	require.NoError(t, err)
	require.Zero(t, other.Quality.LargestGapDays, "short breaks are not reported")
	require.Zero(t, other.Quality.StaleSources, "profile 2 has no quiet sources of its own")
}

// TestIngestQualityIsolation keeps every indicator scoped to the authorized profile.
func TestIngestQualityIsolation(t *testing.T) {
	s := qualityFixture(t, 1, 2)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin,duration_played) VALUES
		(1,1,1700000000,'one-measured','listenbrainz_api',100),
		(1,1,1700000100,'one-estimate','listenbrainz_api',NULL),
		(2,1,1700000000,'two-measured','listenbrainz_api',100)`)
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, health.Quality.TotalListens)
	require.EqualValues(t, 1, health.Quality.MissingPlayed)
	other, err := s.IngestHealth(t.Context(), 2)
	require.NoError(t, err)
	require.EqualValues(t, 1, other.Quality.TotalListens)
	require.Zero(t, other.Quality.MissingPlayed)
}
