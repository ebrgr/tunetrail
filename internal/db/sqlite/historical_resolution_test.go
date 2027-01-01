package sqlite

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// relayReceipt seeds a resolver input without calling a historical writer.
func relayReceipt(t *testing.T, s *Sqlite, profile int32, id string, instant time.Time) {
	t.Helper()
	execSQL(t, s, `INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('origin:'||?,?,'listenbrainz',0) ON CONFLICT DO NOTHING`, profile, profile)
	execSQL(t, s, `INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,
		received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version)
		VALUES(?,?,'origin:'||?,1,'listenbrainz','1',?,0,'single',? ,?,'second','start',
		json_object('artist','Artist & Co','title','Relay Track','release','Fixture','client','fixture'),'fixture','1')`,
		id, profile, profile, id, instant.Unix(), instant.Unix())
}

// relayStoreFixture supplies catalog rows and two profiles with configured, approved relays.
// It uses a copied database; a test that needs the path, a second connection or real disk writes takes
// migratedRelayStoreFixture.
func relayStoreFixture(t *testing.T) (*Sqlite, string) {
	t.Helper()
	s, path := copiedDB(t)
	return seedRelayStore(t, s), path
}

// migratedRelayStoreFixture is the same store on a database built by the real migrations.
func migratedRelayStoreFixture(t *testing.T) (*Sqlite, string) {
	t.Helper()
	s, _, path := migrationDB(t, currentSchemaVersion)
	return seedRelayStore(t, s), path
}

func seedRelayStore(t *testing.T, s *Sqlite) *Sqlite {
	t.Helper()
	configureRelayRuntime(t, s)
	seedIdentityHistory(t, s)
	execSQL(t, s, `UPDATE artist_aliases SET alias='Artist & Co' WHERE artist_id=1;
		UPDATE track_aliases SET alias='Relay Track' WHERE track_id=1;
		UPDATE occurrences SET presented_title='Relay Track' WHERE id=1;
		INSERT INTO release_aliases VALUES(1,'Fixture','Canonical',1);
		INSERT INTO relay_destinations(profile_id,url,token) VALUES
			(1,'https://relay.test/prefix','relay-fixture'),(2,'https://else.test','relay-fixture-two')`)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, false))
	require.NoError(t, s.SetIngestReview(t.Context(), 2, false))
	return s
}

// TestResolveIngestLegacyCollision checks current decisions against a pre-upgrade listen.
func TestResolveIngestLegacyCollision(t *testing.T) {
	for _, tc := range []struct {
		name, state, reason string
		review              bool
	}{
		{"disabled", "duplicate", "review_deferred", false},
		{"enabled", "pending_duplicate", "legacy_identity_collision", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := relayStoreFixture(t)
			require.NoError(t, s.SetIngestReview(t.Context(), 1, tc.review))
			relayReceipt(t, s, 1, "collision", time.Unix(42, 0))
			claim, snapshot, instant, err := s.claimNextIngest(t.Context())
			require.NoError(t, err)
			require.Equal(t, "collision", claim.id)
			for range 2 {
				require.NoError(t, s.resolveIngestClaim(t.Context(), claim, snapshot, instant, nil))
				require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listens`))
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_revisions WHERE receipt_id='collision'`))
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id='collision'
					AND state=? AND json_extract(reason_codes,'$[0]')=?`, tc.state, tc.reason))
			}
		})
	}
}
