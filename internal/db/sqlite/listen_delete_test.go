package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/stretchr/testify/require"
)

// historyMSID derives the recording MSID of the profile's listen at the given second
// exactly like GET user/{user}/listens does, so the test deletes what a client read.
func historyMSID(t *testing.T, s *Sqlite, at int64) string {
	t.Helper()
	page, err := s.ListenBrainzHistory(db.WithProfile(t.Context(), 1), nil, nil, 25)
	require.NoError(t, err)
	for _, item := range page.Listens {
		if item["listened_at"].(int64) != at {
			continue
		}
		msid, err := listenbrainz.DeriveRecordingMSID(item["track_metadata"].(map[string]any))
		require.NoError(t, err)
		return msid
	}
	require.Fail(t, "no listen at second", at)
	return ""
}

// TestDeleteListensByRecordingMSID removes only the matching events at the exact
// second and, in the same transaction, the pending duplicate-review receipts for
// the same occurrence and second, while the cascades clear receipts, outbox rows
// and event metadata (ISSUE-353).
func TestDeleteListensByRecordingMSID(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	ctx := db.WithProfile(t.Context(), 1)
	snapshot := ingest.Snapshot{Title: "Delete Track", Artist: "Delete Artist", Release: "Delete Album"}
	// Dated seconds only: history reads ignore earlier (undated) listens.
	at := int64(db.DatedListenStart) + 100
	later := int64(db.DatedListenStart) + 200

	// Accepted listen at the target second, plus its duplicate-review receipt.
	first := admitOccurrenceFixture(t, s, snapshot, at, "first")
	resolveOccurrenceFixture(t, s, nil)
	pending := admitOccurrenceFixture(t, s, snapshot, at, "second")
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, "pending_duplicate", scalarStr(t, s, `SELECT state FROM ingest_events WHERE receipt_id=?`, pending))
	// The next second keeps its own accepted listen and pending review.
	other := admitOccurrenceFixture(t, s, snapshot, later, "third")
	resolveOccurrenceFixture(t, s, nil)
	otherPending := admitOccurrenceFixture(t, s, snapshot, later, "fourth")
	resolveOccurrenceFixture(t, s, nil)
	require.Equal(t, "pending_duplicate", scalarStr(t, s, `SELECT state FROM ingest_events WHERE receipt_id=?`, otherPending))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at IN (?,?)`, at, later))

	// Wire an open relay item and one event metadata value on the target event.
	var event100 string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 AND listened_at=?`, at).Scan(&event100))
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('dest:1',1,'relay',0)`)
	execSQL(t, s, `INSERT INTO outbox(id,profile_id,destination_id,event_id,operation,delivery_key,created_at)
		VALUES('out-1',1,'dest:1',?,'single','k',0)`, event100)
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,value,instance,source,observed_at)
		SELECT 1,o.recording_id,o.id,?,'genre','pop','fixture','fixture','2020-01-01T00:00:00Z'
		FROM occurrences o WHERE o.id=(SELECT track_id FROM listens WHERE event_id=?)`, event100, event100)

	msid := historyMSID(t, s, at)
	deleted, err := s.DeleteListensByRecordingMSID(ctx, msid, at, listenbrainz.DeriveRecordingMSID)
	require.NoError(t, err)
	require.Equal(t, 1, deleted)
	// Only the target second is gone; the neighbouring one is untouched.
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=?`, at))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=?`, later))
	// The accepted receipt cascaded with its event and the pending review receipt
	// was removed in the same transaction; the next second keeps both.
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, first))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, pending))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, other))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, otherPending))
	// Open relay items and event metadata fall with the event.
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM outbox WHERE event_id=?`, event100))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE event_id=?`, event100))
	// A second call for the same pair finds nothing and changes nothing.
	deleted, err = s.DeleteListensByRecordingMSID(ctx, msid, at, listenbrainz.DeriveRecordingMSID)
	require.NoError(t, err)
	require.Equal(t, 0, deleted)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=?`, later))
	// A wrong MSID at the same second also leaves the neighbouring listen alone.
	deleted, err = s.DeleteListensByRecordingMSID(ctx, "d23f4719-9212-49f0-ad08-ddbfbfc50d6f", later, listenbrainz.DeriveRecordingMSID)
	require.NoError(t, err)
	require.Equal(t, 0, deleted)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=?`, later))
}

// TestDeleteListensByRecordingMSIDInvalidInput rejects missing scope and identity.
func TestDeleteListensByRecordingMSIDInvalidInput(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	_, err := s.DeleteListensByRecordingMSID(context.Background(), "d23f4719-9212-49f0-ad08-ddbfbfc50d6f", 100, listenbrainz.DeriveRecordingMSID)
	require.ErrorIs(t, err, db.ErrInvalidInput)
	_, err = s.DeleteListensByRecordingMSID(db.WithProfile(t.Context(), 1), "", 100, listenbrainz.DeriveRecordingMSID)
	require.ErrorIs(t, err, db.ErrInvalidInput)
}
