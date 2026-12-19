package sqlite

import (
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// slimCurrentStore returns a current database with one profile, ready to admit and resolve.
func slimCurrentStore(t *testing.T) *Sqlite {
	t.Helper()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, false))
	return s
}

// receiptShape reads what a receipt stores, what readers see and how many revisions it has.
func receiptShape(t *testing.T, s *Sqlite, id string) (stored, seen string, revisions []string) {
	t.Helper()
	require.NoError(t, s.db.QueryRow(`SELECT
		coalesce(stored_reason_codes,'-')||' '||coalesce(stored_evidence,'-')||' '||coalesce(stored_rule_version,'-'),
		reason_codes||' '||evidence||' '||coalesce(rule_version,'-') FROM ingest_events WHERE receipt_id=?`, id).Scan(&stored, &seen))
	rows, err := s.db.Query(`SELECT author||':'||decision FROM ingest_revisions WHERE receipt_id=? ORDER BY resolution_version`, id)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var revision string
		require.NoError(t, rows.Scan(&revision))
		revisions = append(revisions, revision)
	}
	require.NoError(t, rows.Err())
	return stored, seen, revisions
}

// TestAcceptedReceiptStoresNoDerivedResult follows the normal path and its departures through the writers.
func TestAcceptedReceiptStoresNoDerivedResult(t *testing.T) {
	s := slimCurrentStore(t)
	item := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album"}
	first := admitOccurrenceFixture(t, s, item, 1000, "first")
	require.Equal(t, 1000, scalar(t, s, `SELECT listened_at FROM ingest_events WHERE receipt_id=? AND typeof(listened_at)='integer'`, first))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND resolved_at IS NULL`, first))
	resolveOccurrenceFixture(t, s, nil)
	stored, seen, revisions := receiptShape(t, s, first)
	require.Equal(t, "- - -", stored)
	require.Equal(t, `["distinct_occurrence_event"] {"precision":"second"} occurrence-v1`, seen)
	require.Empty(t, revisions)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND resolved_at IS NOT NULL`, first))

	// An exact repeat is a duplicate, which keeps its explicit result and its automatic revision.
	repeat := admitOccurrenceFixture(t, s, item, 1000, "repeat")
	resolveOccurrenceFixture(t, s, nil)
	stored, seen, revisions = receiptShape(t, s, repeat)
	require.Equal(t, stored, seen)
	require.Contains(t, seen, `["review_deferred"] {"candidates":`)
	require.Equal(t, []string{"automatic:same"}, revisions)

	// A nearby listen is accepted with candidates: the default reason stays derived only when it applies.
	near := admitOccurrenceFixture(t, s, item, 1001, "near")
	resolveOccurrenceFixture(t, s, nil)
	stored, seen, revisions = receiptShape(t, s, near)
	require.Equal(t, stored[:len(`["review_deferred"]`)], `["review_deferred"]`)
	require.Contains(t, stored, `"candidates"`)
	require.True(t, strings.HasSuffix(stored, " occurrence-v1"))
	require.Equal(t, stored, seen)
	require.Empty(t, revisions)

	// A pending receipt keeps everything; the user decision appends the user revision only.
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	pending := admitOccurrenceFixture(t, s, item, 1002, "pending")
	resolveOccurrenceFixture(t, s, nil)
	stored, seen, revisions = receiptShape(t, s, pending)
	require.Equal(t, stored, seen)
	require.Equal(t, []string{"automatic:review"}, revisions)
	// The review queue shows the stored seconds as the same UTC instant as before.
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, health.Reviews, 1)
	require.NotNil(t, health.Reviews[0].ListenedAt)
	require.Equal(t, time.Unix(1002, 0).UTC(), *health.Reviews[0].ListenedAt)
	require.NoError(t, s.ResolveIngestReview(t.Context(), 1, 7, db.IngestReviewDecision{Receipt: pending, Version: 1, Value: "different"}))
	_, seen, revisions = receiptShape(t, s, pending)
	require.Contains(t, seen, `["distinct_occurrence_event"] {"candidates":`)
	require.Equal(t, []string{"automatic:review", "user:different"}, revisions)

	// A catalog merge appends its own revision to accepted receipts that had none.
	require.NoError(t, s.SetIngestReview(t.Context(), 1, false))
	merged := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Other edition"}, 3000, "edition")
	resolveOccurrenceFixture(t, s, nil)
	var from, to int32
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, merged).Scan(&from))
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first).Scan(&to))
	_, _, revisions = receiptShape(t, s, merged)
	require.Empty(t, revisions)
	require.NoError(t, s.MergeTracks(t.Context(), from, to))
	stored, seen, revisions = receiptShape(t, s, merged)
	require.Equal(t, "- - -", stored)
	require.Equal(t, `["distinct_occurrence_event"] {"precision":"second"} occurrence-v1`, seen)
	require.Equal(t, []string{"catalog:different"}, revisions)

	// A held receipt stores its whole result, even when the evidence holds only the precision.
	held := admitOccurrenceFixture(t, s, item, 4000, "held")
	execSQL(t, s, `UPDATE ingest_events SET stored_reason_codes='["client_batch_conflict"]' WHERE receipt_id=?`, held)
	resolveOccurrenceFixture(t, s, nil)
	stored, seen, revisions = receiptShape(t, s, held)
	require.Equal(t, `["client_batch_conflict"] {"precision":"second"} occurrence-v1`, stored)
	require.Equal(t, stored, seen)
	require.Equal(t, []string{"automatic:review"}, revisions)
}

// TestAcceptedReceiptKeepsMusicBrainzEvidence stores only the part that departs from the normal result.
func TestAcceptedReceiptKeepsMusicBrainzEvidence(t *testing.T) {
	s := slimCurrentStore(t)
	release := uuid.New()
	track := mbz.MusicBrainzReleaseTrack{Title: "Song", Position: 1, ID: uuid.NewString()}
	track.Recording.ID = fixtureRecording
	client := &occurrenceReleaseFixture{releases: map[uuid.UUID]*mbz.MusicBrainzRelease{release: {ID: release.String(), Title: "Another album",
		Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: []mbz.MusicBrainzReleaseTrack{track}}}}}}
	id := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album", ReleaseMBID: release.String(),
		Recording: fixtureRecording, TrackMBID: track.ID, DiscNumber: 1, TrackNumber: 1}, 2000, "verified")
	resolveOccurrenceFixture(t, s, client)
	requireReceiptState(t, s, id, "accepted")
	stored, seen, revisions := receiptShape(t, s, id)
	require.True(t, strings.HasPrefix(stored, `- {"precision":"second","musicbrainz":`), stored)
	require.True(t, strings.HasSuffix(stored, " -"), stored)
	require.Contains(t, seen, `["distinct_occurrence_event"] {"precision":"second","musicbrainz":`)
	require.Empty(t, revisions)
}

// TestReceiptTimeOutsideRangeIsRejected keeps the previous verdict for an instant the text could not hold.
func TestReceiptTimeOutsideRangeIsRejected(t *testing.T) {
	for _, at := range []time.Time{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-1, 12, 31, 0, 0, 0, 0, time.UTC)} {
		s := slimCurrentStore(t)
		results, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz,
			Operation: "single", ReceivedAt: time.Unix(1, 0),
			Items: []ingest.Item{{ListenedAt: at, Snapshot: ingest.Snapshot{Artist: "A", Title: "T"}}}})
		require.NoError(t, err)
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE listened_at IS NULL`))
		resolveOccurrenceFixture(t, s, nil)
		require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=? AND state='invalid'
			AND reason_codes='["invalid_listened_at"]' AND resolved_at IS NOT NULL`, results[0].ReceiptID))
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens`))
	}
	for _, at := range []time.Time{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)} {
		require.True(t, storedReceiptTime(at).Valid, at)
	}
}
