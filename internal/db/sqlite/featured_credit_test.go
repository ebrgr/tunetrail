package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestFeaturedCreditImport verifies file receipts resolve against the destination
// catalog while retaining the text sent by the importer.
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
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrence_credits
		WHERE occurrence_id=(SELECT occurrence_id FROM ingest_events WHERE receipt_id=?)`, id))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrence_credits c ON c.occurrence_id=e.occurrence_id
		WHERE e.receipt_id=? AND json_extract(e.original_snapshot,'$.artist_names') IS NULL
		AND json_extract(e.original_snapshot,'$.title')=? AND c.artist_id=11 AND c.name='Florence and the Machine' AND c.position=1`, id, snapshot.Title))
}
