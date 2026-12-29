package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestFeaturedCreditImport keeps the imported credit as supplied in the artist field.
func TestFeaturedCreditImport(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	execSQL(t, s, `INSERT INTO artists(id) VALUES(10),(11);
		INSERT INTO artist_aliases VALUES(10,'Host','User',1),(11,'Florence and the Machine','User',1)`)
	snapshot := ingest.Snapshot{Artist: "Host", Title: "Song (feat. Florence and the Machine)"}
	receipts, err := s.AdmitOccurrence(ctx, ingest.Batch{
		ProfileID: 1, Source: ingest.ShadowSourceFile, Operation: "import", FileFormat: "listenbrainz",
		FileDigest: ingest.Digest([]byte("fictional featured credit import")), ReceivedAt: time.Now(),
		Items: []ingest.Item{{Snapshot: snapshot, ListenedAt: time.Unix(1700000000, 0)}},
	})
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	resolveOccurrenceFixture(t, s, nil)
	id := receipts[0].ReceiptID
	requireReceiptState(t, s, id, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits
		WHERE occurrence_id=(SELECT occurrence_id FROM ingest_events WHERE receipt_id=?)`, id))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrence_credits c ON c.occurrence_id=e.occurrence_id
		WHERE e.receipt_id=? AND json_extract(e.original_snapshot,'$.artist_names') IS NULL
		AND json_extract(e.original_snapshot,'$.title')=? AND c.artist_id=10 AND c.name='Host' AND c.position=0`, id, snapshot.Title))
}

// TestFeaturedCreditHistory pins the four historical credit cases from the review.
func TestFeaturedCreditHistory(t *testing.T) {
	const stamp int64 = 1700000000
	for _, tc := range []struct {
		name, artist, title string
		existing            bool
		stamp               int64
		state               string
		listens             int
	}{
		{"resend", "Host", "Song (feat. Guest)", true, stamp, "duplicate", 1},
		{"new listen of track with host credit", "Host", "Song (feat. Guest)", true, stamp + 300, "accepted", 2},
		{"new listen of track with combined artist", "Host feat. Guest", "Song", true, stamp + 300, "accepted", 2},
		{"main artist of new track", "Host feat. Guest", "Song", false, stamp, "accepted", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewInMemory()
			require.NoError(t, err)
			ctx := t.Context()
			t.Cleanup(func() { s.Close(ctx) })
			testfixtures.Profile(t, s, 1, "one", "One", 0)
			require.NoError(t, s.SetIngestReview(ctx, 1, false))
			snapshot := ingest.Snapshot{Artist: tc.artist, Title: tc.title, Release: "Album"}
			var originalTrack int
			if tc.existing {
				// Seed the original appearance with the credits stored by the previous resolver.
				original := snapshot
				original.ArtistNames = []string{tc.artist}
				id := admitOccurrenceFixture(t, s, original, stamp, "original")
				resolveOccurrenceFixture(t, s, nil)
				requireReceiptState(t, s, id, "accepted")
				originalTrack = scalar(t, s, "SELECT track_id FROM listens")
			}
			id := admitOccurrenceFixture(t, s, snapshot, tc.stamp, "incoming")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, id, tc.state)
			require.Equal(t, tc.listens, scalar(t, s, "SELECT count(*) FROM listens"))
			require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM tracks"))
			require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM releases"))
			track := scalar(t, s, "SELECT track_id FROM listens ORDER BY listened_at DESC LIMIT 1")
			if tc.existing {
				require.Equal(t, originalTrack, track)
			}
			require.Equal(t, 1, scalar(t, s, "SELECT count(*) FROM artist_tracks WHERE track_id=?", track))
			require.Equal(t, tc.artist, scalarStr(t, s, `SELECT a.alias FROM artist_tracks at
				JOIN artist_aliases a USING (artist_id) WHERE at.track_id=? AND at.is_primary=1 AND a.is_primary=1`, track))
		})
	}
}
