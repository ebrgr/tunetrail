package sqlite

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestIngestDigestUpgrade preserves v1 keyed retries while detecting changes to v1 fields.
func TestIngestDigestUpgrade(t *testing.T) {
	ctx := context.Background()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	// Store the v1 bytes and batch digest exactly as the old adapter wrote them.
	legacySnapshot := `{"artist":"A","title":"T"}`
	oldDigest := ingest.Digest([]byte(legacySnapshot))
	batchDigest := ingest.Digest([]byte(fmt.Sprintf(`["%s"]`, oldDigest)))
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('listenbrainz:1',1,'listenbrainz',0);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
			operation,received_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,client_idempotency_key,batch_digest,state,duplicate_decision,identity_status,resolved_at,event_id,occurrence_id,recording_id,resolution_version)
		VALUES('v1',1,'listenbrainz:1',1,'listenbrainz','1','batch',0,'single',0,'estimated','unknown',?,?,'sha256-json-v1','key',?,'duplicate','same','resolved',1,(SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1 AND listened_at=42),1,(SELECT recording_id FROM occurrences WHERE id=1),1)`,
		legacySnapshot, oldDigest, batchDigest)
	batch := ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: "key", ReceivedAt: time.Now(),
		Items: []ingest.Item{{Snapshot: ingest.Snapshot{Artist: "A", Title: "T",
			ArtistMbidMappings: []ingest.ArtistMapping{{Name: "A", MBID: "12345678-1234-4321-abcd-000000000001"}}}}}}
	retry, err := s.AdmitOccurrence(ctx, batch)
	require.NoError(t, err)
	require.Equal(t, "v1", retry[0].ReceiptID)
	require.Equal(t, "same", retry[0].Decision)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id='v1'`))
	batch.Items[0].Snapshot.Title = "Changed"
	retry, err = s.AdmitOccurrence(ctx, batch)
	require.NoError(t, err)
	require.True(t, retry[0].Replay)
	require.Equal(t, "v1", retry[0].ReceiptID)
	require.Equal(t, "same", retry[0].Decision)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id='v1' AND digest_version=?`, ingest.DigestVersion))
}

// TestExpiredIngestLeaseCanBeReclaimed checks CAS while the new claim is still open.
func TestExpiredIngestLeaseCanBeReclaimed(t *testing.T) {
	ctx := context.Background()
	s, _, path := migrationDB(t, currentSchemaVersion)
	seedIdentityHistory(t, s)
	item := ingest.Snapshot{Artist: "Artist", Title: "Lease Track", Release: "Lease Album"}
	id := admitOccurrenceFixture(t, s, item, 100, "lease")
	first, _, _, err := s.claimNextIngest(ctx)
	require.NoError(t, err)
	require.Equal(t, id, first.id)

	conn, err := openExisting(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	worker := &Sqlite{db: conn}
	unavailable, _, _, err := worker.claimNextIngest(ctx)
	require.NoError(t, err)
	require.Empty(t, unavailable.id)
	execSQL(t, s, `UPDATE ingest_events SET lease_until=unixepoch()-1 WHERE receipt_id=?`, first.id)

	second, _, _, err := worker.claimNextIngest(ctx)
	require.NoError(t, err)
	require.Equal(t, first.id, second.id)
	require.NotEqual(t, first.lease, second.lease)
	require.Equal(t, first.work+1, second.work)
	first.unix = 100
	second.unix = 100
	first.snapshot, second.snapshot = item, item
	require.NoError(t, s.finishOccurrence(ctx, first, occurrenceProof{}))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=100`))
	require.NoError(t, worker.finishOccurrence(ctx, second, occurrenceProof{}))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=100`))
}
