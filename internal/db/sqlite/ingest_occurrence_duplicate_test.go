package sqlite

import (
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestOccurrenceDistinctSameSecond preserves known separate deliveries in both review modes.
func TestOccurrenceDistinctSameSecond(t *testing.T) {
	for _, review := range []bool{false, true} {
		for _, source := range []string{ingest.ShadowSourceFile, ingest.ShadowSourceListenBrainz} {
			t.Run(fmt.Sprintf("%s/review=%t", source, review), func(t *testing.T) {
				ctx := t.Context()
				s := convertedOccurrenceFixture(t)
				require.NoError(t, s.SetIngestReview(ctx, 1, review))
				snapshot := ingest.Snapshot{Title: "Identical tracks", Artist: "Artist", Release: "Album"}
				item := ingest.Item{ListenedAt: time.Unix(5000, 0), Snapshot: snapshot}
				batch := ingest.Batch{ProfileID: 1, Source: source, Operation: "import", ReceivedAt: time.Now(),
					Items: []ingest.Item{item, item}}
				if source == ingest.ShadowSourceFile {
					batch.FileFormat, batch.FileDigest = "lastfm", ingest.Digest([]byte("two identical lines"))
					batch.Items[1].Ordinal = 1
				} else {
					batch.Items[0].ExternalNamespace, batch.Items[1].ExternalNamespace = "fixture", "fixture"
					batch.Items[0].ExternalID, batch.Items[1].ExternalID = "first", "second"
				}
				admitted, err := s.AdmitOccurrence(ctx, batch)
				require.NoError(t, err)
				require.Len(t, admitted, 2)
				for range admitted {
					resolveOccurrenceFixture(t, s, nil)
				}
				requireReceiptState(t, s, admitted[0].ReceiptID, "accepted")
				requireReceiptState(t, s, admitted[1].ReceiptID, "accepted")
				require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=5000`))
			})
		}
	}
}

// TestOccurrenceTrustedReplay replays a trusted external key as a silent duplicate in both review
// modes: the original receipt answers and no review is opened (ISSUE-229).
func TestOccurrenceTrustedReplay(t *testing.T) {
	for _, review := range []bool{false, true} {
		t.Run(fmt.Sprintf("review=%t", review), func(t *testing.T) {
			ctx := t.Context()
			s := convertedOccurrenceFixture(t)
			require.NoError(t, s.SetIngestReview(ctx, 1, review))
			batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(),
				Items: []ingest.Item{{ExternalNamespace: "fixture", ExternalID: "stable", ListenedAt: time.Unix(5000, 0),
					Snapshot: ingest.Snapshot{Title: "Trusted replay", Artist: "Artist", Release: "Album",
						Client: "Navidrome", MediaPlayer: "Navidrome", SubmissionClient: "Pano", ClientVersion: "1.2"}}}}
			admit := func() ingest.Result {
				t.Helper()
				result, err := s.AdmitOccurrence(ctx, batch)
				require.NoError(t, err)
				require.Len(t, result, 1)
				return result[0]
			}
			original := admit()
			resolveOccurrenceFixture(t, s, nil)
			for range 2 {
				replay := admit()
				require.Equal(t, original.ReceiptID, replay.ReceiptID)
				require.True(t, replay.Replay)
				require.False(t, replay.Pending)
			}
			// Origin declarations must not turn an identical resend into a new observation.
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id=?`, original.ReceiptID))
			requireReceiptState(t, s, original.ReceiptID, "accepted")
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=5000`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE external_event_id='stable'`))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE state LIKE 'pending%'`))
			health, err := s.IngestHealth(ctx, 1)
			require.NoError(t, err)
			require.Empty(t, health.Reviews)
		})
	}
}

// TestOccurrenceUntrustedDuplicateStillReviewed keeps the review for a duplicate that has no
// trusted external key: same track and second, different untrusted deliveries (ISSUE-229).
func TestOccurrenceUntrustedDuplicateStillReviewed(t *testing.T) {
	ctx := t.Context()
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(ctx, 1, true))
	item := ingest.Item{ListenedAt: time.Unix(5000, 0), Snapshot: ingest.Snapshot{Title: "Untrusted", Artist: "Artist", Release: "Album"}}
	admit := func(op string) ingest.Result {
		t.Helper()
		result, err := s.AdmitOccurrence(ctx, ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz,
			Operation: op, ReceivedAt: time.Now(), Items: []ingest.Item{item}})
		require.NoError(t, err)
		require.Len(t, result, 1)
		return result[0]
	}
	first := admit("single")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, first.ReceiptID, "accepted")
	second := admit("import")
	require.NotEqual(t, first.ReceiptID, second.ReceiptID)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, second.ReceiptID, "pending_duplicate")
	health, err := s.IngestHealth(ctx, 1)
	require.NoError(t, err)
	require.Len(t, health.Reviews, 1)
}
