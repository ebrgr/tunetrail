package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// The re-delivery contract of ISSUE-193 was written before the feature: a player that sends the same
// listen again is recognized whatever happens to the rules between the two deliveries.

// playerBatch is one delivery from a player, with the keys a retry repeats.
func playerBatch(snapshot ingest.Snapshot, clientKey, externalID string) ingest.Batch {
	item := ingest.Item{ListenedAt: time.Unix(5000, 0), Snapshot: snapshot}
	if externalID != "" {
		item.ExternalNamespace, item.ExternalID = "player", externalID
	}
	return ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: clientKey,
		ReceivedAt: time.Now(), Items: []ingest.Item{item}}
}

// TestRedeliveryIgnoresRuleChanges repeats one delivery while a rule is created, activated, edited,
// deactivated and deleted. The original receipt, its digests and its recorded result never change.
func TestRedeliveryIgnoresRuleChanges(t *testing.T) {
	snapshot := ingest.Snapshot{Artist: "Artist", Title: "Song [Official Video]", Release: "Album", Client: "player"}
	suffix := ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: " [Official Video]"}
	for name, keys := range map[string][2]string{"client key": {"batch-1", ""}, "external ID": {"", "event-1"}} {
		for _, startsActive := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " without rule", true: " with rule"}[startsActive], func(t *testing.T) {
				s := convertedOccurrenceFixture(t)
				var rule ingest.Rule
				if startsActive {
					rule = activeRule(t, s, suffix)
				}
				batch := playerBatch(snapshot, keys[0], keys[1])
				first, err := s.AdmitOccurrence(t.Context(), batch)
				require.NoError(t, err)
				receipt := first[0].ReceiptID
				stored := func() []string {
					return column(t, s, `SELECT json_array(e.original_snapshot,e.snapshot_digest,e.batch_digest,e.digest_version,n.result)
						FROM ingest_events e LEFT JOIN ingest_normalizations n USING(receipt_id) ORDER BY e.receipt_id`)
				}
				before := stored()
				again := func(step string) {
					t.Helper()
					results, err := s.AdmitOccurrence(t.Context(), batch)
					require.NoError(t, err, step)
					require.True(t, results[0].Replay, step)
					require.Equal(t, receipt, results[0].ReceiptID, step)
					require.Equal(t, before, stored(), step)
					require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_observations WHERE receipt_id=?`, receipt), step)
				}
				if rule.ID == 0 {
					rule, err = s.SaveMetadataRule(t.Context(), suffix)
					require.NoError(t, err)
					again("created")
					require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
				}
				again("active")
				resolveOccurrenceFixture(t, s, nil)
				again("resolved")
				rule, err = s.SaveMetadataRule(t.Context(), ingest.Rule{ID: rule.ID, Revision: rule.Revision, Field: ingest.FieldTitle,
					Operation: ingest.Replace, Pattern: "Song [Official Video]", Replacement: "Other"})
				require.NoError(t, err)
				again("edited")
				require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
				again("edited and active")
				require.NoError(t, s.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, false))
				again("inactive")
				require.NoError(t, s.DeleteMetadataRule(t.Context(), rule.ID))
				again("deleted")
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE listened_at=5000`))
			})
		}
	}
}

// activeRule creates a rule and turns it on.
func activeRule(t *testing.T, s *Sqlite, rule ingest.Rule) ingest.Rule {
	t.Helper()
	saved, err := s.SaveMetadataRule(t.Context(), rule)
	require.NoError(t, err)
	require.NoError(t, s.SetMetadataRuleActive(t.Context(), saved.ID, saved.Revision, true))
	saved.Active = true
	return saved
}
