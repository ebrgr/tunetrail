package sqlite

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/stretchr/testify/require"
)

// TestOriginDigestReplay verifies identical retries across every stored digest projection.
func TestOriginDigestReplay(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var payload listenbrainz.LbzSubmitListenPayload
	require.NoError(t, json.Unmarshal([]byte(`{"track_metadata":{"artist_name":"A","track_name":"T","additional_info":{"media_player":"Navidrome","submission_client":"Pano","submission_client_version":"1.2"}}}`), &payload))
	item := ingest.Item{Snapshot: ingest.ListenBrainzSnapshot(payload.TrackMeta)}
	for _, version := range []string{ingest.LegacyDigestVersion, ingest.DigestVersionV2, ingest.DigestVersionV3, ingest.DigestVersionV4, ingest.DigestVersion} {
		t.Run(version, func(t *testing.T) {
			digest := item.DigestV3()
			raw, _ := item.Encode()
			if version == ingest.DigestVersion || version == ingest.DigestVersionV4 {
				digest = ingest.Digest(raw)
			} else {
				old := item
				old.Snapshot.MediaPlayer = ""
				old.Snapshot.SubmissionClient = ""
				raw, _ = old.Encode()
			}
			require.Equal(t, ingest.Digest(raw), digest)
			batchDigest := ingest.Digest([]byte(`["` + digest + `"]`))
			execSQL(t, s, `INSERT OR IGNORE INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',0)`)
			execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
    operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,client_idempotency_key,batch_digest,state,duplicate_decision,identity_status,resolved_at,event_id,occurrence_id,recording_id,resolution_version)
    VALUES(?,1,'listenbrainz:1',1,'listenbrainz','1',?,0,'single',0,'estimated','unknown',?,?,?,?,?,'duplicate','same','resolved',1,
    (SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42),1,(SELECT recording_id FROM occurrences WHERE id=1),1)`, version, version, raw, digest, version, version, batchDigest)
			batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: version, ReceivedAt: time.Now(), Items: []ingest.Item{item}}
			for range 2 {
				got, err := s.AdmitOccurrence(t.Context(), batch)
				require.NoError(t, err)
				require.Len(t, got, 1)
				require.True(t, got[0].Replay)
				require.Equal(t, "same", got[0].Decision)
				require.Equal(t, version, got[0].ReceiptID)
				require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id=?`, version))
			}
		})
	}
}

// TestInboxOriginText bounds display labels without changing the grouping key.
func TestInboxOriginText(t *testing.T) {
	for _, value := range []string{strings.Repeat("é", 120), strings.Repeat("é", 121), "\x00\r\nPano\t\u202e"} {
		got := inboxOriginText(value)
		require.LessOrEqual(t, len([]rune(got)), 120)
		require.NotContains(t, got, "\x00")
		require.NotContains(t, got, "\u202e")
	}
	require.Equal(t, strings.Repeat("é", 120), inboxOriginText(strings.Repeat("é", 120)))
	require.Equal(t, "Pano", inboxOriginText("\x00\r\nPano\t\u202e"))
}

// TestInboxOriginProjection accepts old receipts and ignores non-text origin fields.
func TestInboxOriginProjection(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	now := time.Now().Truncate(time.Second)
	execSQL(t, s, `INSERT OR IGNORE INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',0)`)
	for _, tc := range []struct {
		id, snapshot                                        string
		wantClient, wantVersion, wantPlayer, wantSubmission string
	}{
		{"old", `{"client":"Old player","client_version":"0.9"}`, "Old player", "0.9", "", ""},
		{"absent", `{"private":"SECRET","media_player":{"private":"SECRET"},"submission_client":42}`, "", "", "", ""},
		{"new", `{"client":"Player","media_player":"Player","submission_client":"Pano\n\t","client_version":"1.2"}`, "Player", "1.2", "Player", "Pano"},
	} {
		execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version)
   VALUES(?,1,'listenbrainz:1',1,'listenbrainz','1',?,0,'single',?,'second','start',?,'fixture','sha256-json-v3')`, tc.id, tc.id, now.Unix(), tc.snapshot)
		groups, err := s.IngestInbox(t.Context(), 1, nil, now.Add(-time.Hour), now)
		require.NoError(t, err)
		found := false
		for _, g := range groups {
			if g.Client == tc.wantClient {
				require.Equal(t, tc.wantClient, g.Origin.Client)
				require.Equal(t, tc.wantVersion, g.Origin.ClientVersion)
				require.Equal(t, tc.wantPlayer, g.Origin.MediaPlayer)
				require.Equal(t, tc.wantSubmission, g.Origin.SubmissionClient)
				found = true
			}
		}
		require.True(t, found)
	}
}
