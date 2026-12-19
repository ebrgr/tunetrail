package sqlite

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/stretchr/testify/require"
)

// originEvidence087 represents only fictional client metadata and a synthetic track.
func originEvidence087(t *testing.T) ingest.Snapshot {
	t.Helper()
	var p listenbrainz.LbzSubmitListenPayload
	require.NoError(t, json.Unmarshal([]byte(`{"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional origin song","additional_info":{"music_service":"SpOtIfY.CoM","music_service_name":"Spotify declared name","original_submission_client":"Fictional original sender","submission_client":"listenbrainz","origin_url":"https://fictional.example/song?token=synthetic"}}}`), &p))
	return ingest.ListenBrainzSnapshot(p.TrackMeta)
}

// TestOriginEvidenceDurability087 follows receipt admission, worker resolution and listens.event_id for every adapter path.
func TestOriginEvidenceDurability087(t *testing.T) {
	for _, mode := range []string{"live", "file", "reconciliation"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := convertedOccurrenceFixture(t)
			snapshot := originEvidence087(t)
			batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: "fictional-key", ReceivedAt: time.Now(), Items: []ingest.Item{{Snapshot: snapshot, ListenedAt: time.Unix(5000, 0)}}}
			if mode != "live" {
				batch.Source = "file"
				batch.Operation = "import"
				batch.ClientKey = ""
				batch.FileFormat = "listenbrainz"
				batch.FileDigest = ingest.Digest([]byte("fictional-file"))
				batch.Reconcile = mode == "reconciliation"
			}
			got, err := s.AdmitOccurrence(ctx, batch)
			require.NoError(t, err)
			require.Len(t, got, 1)
			receipt := got[0].ReceiptID
			before := scalarStr(t, s, `SELECT original_snapshot FROM ingest_events WHERE receipt_id=?`, receipt)
			require.Contains(t, before, `"music_service":"SpOtIfY.CoM"`)
			require.NotContains(t, before, "token=")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, receipt, "accepted")
			require.Equal(t, before, scalarStr(t, s, `SELECT original_snapshot FROM ingest_events WHERE receipt_id=?`, receipt))
			linked := scalarStr(t, s, `SELECT e.original_snapshot FROM listens l JOIN ingest_events e ON (e.profile_id,e.event_id)=(l.profile_id,l.event_id) WHERE e.receipt_id=?`, receipt)
			require.Equal(t, before, linked)
			require.Equal(t, "listenbrainz", scalarStr(t, s, `SELECT client FROM listens WHERE profile_id=1 AND listened_at=5000`))
			for range 2 {
				retry, err := s.AdmitOccurrence(ctx, batch)
				require.NoError(t, err)
				require.True(t, retry[0].Replay)
				require.Equal(t, receipt, retry[0].ReceiptID)
				require.False(t, retry[0].Pending)
			}
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id=?`, receipt))
			// The current TuneTrail profile export projects catalog/provenance, not the original origin snapshot.
			exported, err := s.GetExportPage(ctx, db.GetExportPageOpts{ProfileID: 1, Limit: 100})
			require.NoError(t, err)
			found := false
			for _, e := range exported {
				if e.ListenedAt.Unix() == 5000 {
					found = true
					raw, err := json.Marshal(e)
					require.NoError(t, err)
					require.NotContains(t, string(raw), "SpOtIfY.CoM")
					require.NotContains(t, string(raw), "original_submission_client")
				}
			}
			require.True(t, found)
		})
	}
}

// TestOriginEvidenceHistoricalReplay087 verifies optional provenance cannot create a conflict or a second listen on keyed retries.
func TestOriginEvidenceHistoricalReplay087(t *testing.T) {
	for _, version := range []string{ingest.LegacyDigestVersion, ingest.DigestVersionV2, ingest.DigestVersionV3, ingest.DigestVersionV4, ingest.DigestVersion} {
		t.Run(version, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			ctx := t.Context()
			rich := originEvidence087(t)
			old := rich
			old.MusicService = ""
			old.MusicServiceName = ""
			old.OriginalSubmissionClient = ""
			old.OriginURL = ""
			item := ingest.Item{Snapshot: old, ListenedAt: time.Unix(5000, 0)}
			batch := ingest.Batch{ProfileID: 1, Source: "listenbrainz", Operation: "single", ClientKey: "fictional-stable", ReceivedAt: time.Now(), Items: []ingest.Item{item}}

			digest := item.DigestV4()
			switch version {
			case ingest.LegacyDigestVersion:
				digest = item.LegacyDigest("listenbrainz", "")
			case ingest.DigestVersionV2:
				digest = item.DigestV2("listenbrainz", "")
			case ingest.DigestVersionV3:
				digest = item.DigestV3()
			}
			projected := item
			if version != ingest.DigestVersionV4 && version != ingest.DigestVersion {
				projected.Snapshot.MediaPlayer = ""
				projected.Snapshot.SubmissionClient = ""
			}
			raw, _ := projected.Encode()
			receipt := "fictional-historical-" + version
			execSQL(t, s, `INSERT OR IGNORE INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',0)`)
			execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
                operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,client_idempotency_key,batch_digest,
                state,duplicate_decision,identity_status,resolved_at,event_id,occurrence_id,recording_id,resolution_version)
                VALUES(?,1,'listenbrainz:1',1,'listenbrainz','1',?,0,'single',0,'estimated','unknown',?,?,?,?,?,'duplicate','same','resolved',1,
                (SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42),1,(SELECT recording_id FROM occurrences WHERE id=1),1)`,
				receipt, receipt, raw, digest, version, "fictional-stable", ingest.Digest([]byte(fmt.Sprintf(`["%s"]`, digest))))
			original := string(raw)

			batch.Items[0].Snapshot = rich
			for range 2 {
				retry, err := s.AdmitOccurrence(ctx, batch)
				require.NoError(t, err)
				require.True(t, retry[0].Replay)
				require.False(t, retry[0].Pending)
				require.Equal(t, receipt, retry[0].ReceiptID)
			}
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42`))
			require.Equal(t, original, scalarStr(t, s, `SELECT original_snapshot FROM ingest_events WHERE receipt_id=?`, receipt))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id=? AND json_extract(original_snapshot,'$.music_service')='SpOtIfY.CoM'`, receipt))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE state LIKE 'pending%'`))
			require.False(t, strings.Contains(original, "SpOtIfY.CoM"), "old original stays immutable; richer retry is in observations")
		})
	}
}

// TestDuplicateOriginRetention087 distinguishes marking a duplicate from explicitly discarding an unresolved receipt.
func TestDuplicateOriginRetention087(t *testing.T) {
	ctx := t.Context()
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(ctx, 1, true))
	snapshot := originEvidence087(t)
	batch := ingest.Batch{ProfileID: 1, Source: "listenbrainz", Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{{Snapshot: snapshot, ListenedAt: time.Unix(5000, 0)}}}
	first, err := s.AdmitOccurrence(ctx, batch)
	require.NoError(t, err)
	resolveOccurrenceFixture(t, s, nil)
	batch.Operation = "import"
	second, err := s.AdmitOccurrence(ctx, batch)
	require.NoError(t, err)
	resolveOccurrenceFixture(t, s, nil)
	id := second[0].ReceiptID
	before := scalarStr(t, s, `SELECT original_snapshot FROM ingest_events WHERE receipt_id=?`, id)
	health, err := s.IngestHealth(ctx, 1)
	require.NoError(t, err)
	require.Len(t, health.Reviews, 1)
	review := health.Reviews[0]
	require.NotEmpty(t, review.Candidates)
	require.NoError(t, s.ResolveIngestReview(ctx, 1, 1, db.IngestReviewDecision{Receipt: id, Version: review.Version, Value: "same", Candidate: review.Candidates[0].Event}))
	requireReceiptState(t, s, id, "duplicate")
	require.Equal(t, before, scalarStr(t, s, `SELECT original_snapshot FROM ingest_events WHERE receipt_id=?`, id))
	require.Equal(t, scalarStr(t, s, `SELECT event_id FROM ingest_events WHERE receipt_id=?`, first[0].ReceiptID), scalarStr(t, s, `SELECT event_id FROM ingest_events WHERE receipt_id=?`, id))
	_, err = s.IngestDiscardPreview(ctx, 1, id, 1)
	require.ErrorIs(t, err, db.ErrIngestDiscardListen, "linked duplicate evidence cannot be discarded as pending")
	third, err := s.AdmitOccurrence(ctx, batch)
	require.NoError(t, err)
	resolveOccurrenceFixture(t, s, nil)
	pending := third[0].ReceiptID
	preview, err := s.IngestDiscardPreview(ctx, 1, pending, 1)
	require.NoError(t, err)
	require.Len(t, preview.Receipts, 1)
	require.NoError(t, s.DiscardIngestPending(ctx, 1, 1, pending, preview.Receipts[0].Digest))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id=?`, pending))
	require.NotContains(t, scalarStr(t, s, `SELECT reason_codes FROM ingest_discards WHERE receipt_id=?`, pending), "SpOtIfY.CoM", "discard audit keeps reasons, not origin evidence")
}
