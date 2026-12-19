package sqlite

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestStandaloneArtistsCreateAndReuse covers repeated and distinct release-less presentations.
func TestStandaloneArtistsCreateAndReuse(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	for i, title := range []string{"First", "First", "Second"} {
		receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: title, Artist: "Unknown exact name"}, 3000+int64(i)*10, "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, receipt, "accepted")
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Unknown exact name'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Unknown exact name' AND artist_id IS NOT NULL`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM occurrence_credits WHERE name='Unknown exact name'`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens WHERE listened_at>=3000`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM tracks t JOIN occurrences o ON o.id=t.id WHERE o.release_id IS NULL`))
}

// TestStandaloneArtistsHomonyms reuses a linked occurrence and leaves new songs unresolved.
func TestStandaloneArtistsHomonyms(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Solo", Artist: "Twin"}, 3100, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, receipt, "accepted")
	artist, err := s.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Twin"})
	require.NoError(t, err)
	receipt = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Solo", Artist: "Twin"}, 3110, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, receipt, "accepted")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Twin' AND artist_id IS NULL`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens WHERE listened_at>=3100`))
	receipt = admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "New song", Artist: "Twin"}, 3120, "")
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, receipt, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Twin' AND artist_id IS NULL`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Twin'`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE artist_id=?`, artist.ID))
}

// TestStandaloneArtistProfileAliases rejects foreign primary imports and imported secondary aliases.
func TestStandaloneArtistProfileAliases(t *testing.T) {
	for _, scenario := range []struct {
		name, source string
		primary      bool
		reuse        bool
	}{
		{"own primary", "ProfileImport:1", true, true},
		{"foreign primary", "ProfileImport:2", true, false},
		{"own secondary", "ProfileImport:1", false, false},
		{"foreign secondary", "ProfileImport:2", false, false},
		{"global secondary", "Manual", false, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Scoped artist',?,?)`, scenario.source, scenario.primary)
			receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Scoped solo", Artist: "Scoped artist"}, 3200, "")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, receipt, "accepted")
			require.Equal(t, map[bool]int{true: 1, false: 0}[scenario.reuse], scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Scoped artist' AND artist_id=1`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Scoped artist' AND artist_id IS NOT NULL`))
		})
	}
}

// standaloneCreditFixture makes an unresolved slot heard only by the named profiles.
func standaloneCreditFixture(t *testing.T, s *Sqlite, id int, name string, profiles ...int) {
	t.Helper()
	execSQL(t, s, `INSERT INTO recordings DEFAULT VALUES`)
	execSQL(t, s, `INSERT INTO occurrences(id,recording_id,presented_title) VALUES(?,last_insert_rowid(),'Unreleased')`, id)
	execSQL(t, s, `INSERT INTO occurrence_credits VALUES(?,0,?,NULL)`, id, name)
	for _, profile := range profiles {
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(?,?,4000)`, profile, id)
	}
}

// TestStandaloneArtistMergeExactAndAtomic covers previews, rollback, exact case and remaining ambiguity.
func TestStandaloneArtistMergeExactAndAtomic(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Twin','Manual',0),(2,'Twin','Manual',0);
 INSERT INTO artists(id) VALUES(3);
 INSERT INTO artist_aliases VALUES(1,'Crowd','Manual',0),(2,'Crowd','Manual',0),(3,'Crowd','Manual',1)`)
	standaloneCreditFixture(t, s, 90, "Twin", 1, 2)
	standaloneCreditFixture(t, s, 91, "twin", 1)
	standaloneCreditFixture(t, s, 92, "Twin Nine", 1)
	standaloneCreditFixture(t, s, 93, "Crowd", 1)
	plan, err := s.PreviewCatalogMutation(t.Context(), db.CatalogPlan{Kind: "artist", Action: "merge", From: 1, To: 2})
	require.NoError(t, err)
	require.Contains(t, plan.AffectedTrackIDs, int32(90))
	require.NotContains(t, plan.AffectedTrackIDs, int32(91))
	tx, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, mergeArtistsIn(t.Context(), tx, 1, 2, false))
	var linked int
	require.NoError(t, tx.QueryRow(`SELECT count(*) FROM occurrence_credits WHERE occurrence_id=90 AND artist_id=2`).Scan(&linked))
	require.Equal(t, 1, linked)
	require.NoError(t, tx.Rollback())
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE artist_id IS NOT NULL`))
	require.NoError(t, s.ApplyCatalogMutation(t.Context(), plan))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=90 AND artist_id=2`))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE artist_id IS NULL`))
	assertForeignKeys(t, s)
}

// TestStandaloneArtistMergeProfileAliases checks uniqueness separately for every listener.
func TestStandaloneArtistMergeProfileAliases(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM artist_aliases; INSERT INTO artist_aliases VALUES
 (1,'Private twin','ProfileImport:1',1),(2,'Private twin','ProfileImport:1',1);
 INSERT INTO artists(id) VALUES(3),(4);
 INSERT INTO artist_aliases VALUES(3,'Private twin','ProfileImport:2',1),(4,'Private twin','ProfileImport:2',1)`)
	standaloneCreditFixture(t, s, 90, "Private twin", 1)
	standaloneCreditFixture(t, s, 91, "Private twin", 2)
	standaloneCreditFixture(t, s, 92, "Private twin", 1, 2)
	require.NoError(t, s.MergeArtists(t.Context(), 1, 2, false))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=90 AND artist_id=2`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE artist_id IS NULL`))
	require.NoError(t, s.MergeArtists(t.Context(), 3, 4, false))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=91 AND artist_id=4`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=92 AND artist_id IS NULL`))
}

// TestStandaloneCreditManualLink requires a current slot and respects imported identity visibility.
func TestStandaloneCreditManualLink(t *testing.T) {
	s := mergeFixture(t)
	standaloneCreditFixture(t, s, 90, "Received spelling", 1)
	credits, err := s.GetUnlinkedOccurrenceCredits(db.WithProfile(t.Context(), 1), 90)
	require.NoError(t, err)
	require.Equal(t, []db.OccurrenceCredit{{Position: 0, Name: "Received spelling"}}, credits)
	_, err = s.GetUnlinkedOccurrenceCredits(db.WithProfile(t.Context(), 2), 90)
	require.ErrorIs(t, err, db.ErrNotFound)
	for _, tc := range []struct {
		position int
		name     string
		artist   int32
	}{
		{1, "Received spelling", 2}, {0, "Other spelling", 2}, {0, "Received spelling", 999},
	} {
		require.ErrorIs(t, s.LinkOccurrenceCredit(t.Context(), 90, tc.position, tc.name, tc.artist), db.ErrConflict)
	}
	require.ErrorIs(t, s.LinkOccurrenceCredit(db.WithProfile(t.Context(), 2), 90, 0, "Received spelling", 2), db.ErrConflict)
	require.NoError(t, s.LinkOccurrenceCredit(t.Context(), 90, 0, "Received spelling", 2))
	require.ErrorIs(t, s.LinkOccurrenceCredit(t.Context(), 90, 0, "Received spelling", 1), db.ErrConflict)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=90 AND artist_id=2 AND name='Received spelling'`))
	execSQL(t, s, `INSERT INTO artists(id) VALUES(3); INSERT INTO artist_aliases VALUES(3,'Private','ProfileImport:1',1)`)
	standaloneCreditFixture(t, s, 91, "Private spelling", 2)
	standaloneCreditFixture(t, s, 92, "Private spelling", 1, 2)
	standaloneCreditFixture(t, s, 93, "Private spelling", 1)
	require.ErrorIs(t, s.LinkOccurrenceCredit(t.Context(), 91, 0, "Private spelling", 3), db.ErrConflict)
	require.ErrorIs(t, s.LinkOccurrenceCredit(t.Context(), 92, 0, "Private spelling", 3), db.ErrConflict)
	require.NoError(t, s.LinkOccurrenceCredit(t.Context(), 93, 0, "Private spelling", 3))
}

// TestStandaloneArchiveArtistRules exercises zero-ID credits without treating ID zero as a mapping.
func TestStandaloneArchiveArtistRules(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprint("owner=", owner), func(t *testing.T) {
			s := mergeFixture(t)
			execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Twin','Manual',0),(2,'Twin','Manual',0),(1,'Own name','ProfileImport:1',1),(2,'Foreign name','ProfileImport:2',1)`)
			ctx := t.Context()
			if owner {
				ctx = db.WithImportedCatalog(ctx, 1)
			}
			var items []*db.ExportItem
			for i, name := range []string{"New name", "New name", "Twin", "Own name", "Foreign name", "Another new name"} {
				items = append(items, &db.ExportItem{EventID: fmt.Sprint(i), EventNamespace: "foreign-events", CatalogNamespace: "foreign-catalog", RecordingID: int64(100 + i), TrackID: int32(100 + i), ListenedAt: time.Unix(5000+int64(i), 0), Provenance: []byte("[]"), TrackAliases: []models.Alias{{Alias: fmt.Sprint("Song ", i), Primary: true}}, Artists: []models.ArtistWithFullAliases{{Name: name}}})
			}
			count, err := s.RestoreArchive(ctx, 1, items)
			require.NoError(t, err)
			require.Equal(t, 6, count)
			require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM occurrence_credits WHERE name='New name'`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Twin' AND artist_id IS NULL`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Own name' AND artist_id=1`))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE name='Foreign name' AND artist_id=2`))
			require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT artist_id) FROM occurrence_credits WHERE name IN ('New name','Another new name')`))
			count, err = s.RestoreArchive(ctx, 1, items)
			require.NoError(t, err)
			require.Zero(t, count)
			if owner {
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='New name' AND source='ProfileImport:1'`))
			}
			assertForeignKeys(t, s)
		})
	}
}

// TestStandaloneArtistEnrichmentFence applies a relink or merge while a provider is in flight.
func TestStandaloneArtistEnrichmentFence(t *testing.T) {
	for _, merge := range []bool{false, true} {
		t.Run(fmt.Sprint("merge=", merge), func(t *testing.T) {
			s := configuredEnrichmentFixture(t)
			s.db.SetMaxOpenConns(2)
			execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Twin','Manual',0); INSERT INTO artists(id) VALUES(2); INSERT INTO artist_aliases VALUES(2,'Twin','Manual',1)`)
			receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Racing song", Artist: "Twin"}, 6000, "")
			resolveOccurrenceFixture(t, s, nil)
			requireReceiptState(t, s, receipt, "accepted")
			occurrence := int32(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt))
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			provider := enrichmentFixture{lookup: func(context.Context, enrichment.Request) enrichment.Result {
				close(entered)
				<-release
				return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{{Entity: "artist", Name: "Twin", Field: "musicbrainz_id", Value: enrichedArtist174, Source: "navidrome-subsonic", ObservedAt: time.Now()}}}
			}}
			go func() { _, err := s.ResolveNextEnrichment(t.Context(), provider); done <- err }()
			<-entered
			if merge {
				require.NoError(t, s.MergeArtists(t.Context(), 1, 2, false))
			} else {
				require.NoError(t, s.LinkOccurrenceCredit(t.Context(), occurrence, 0, "Twin", 2))
			}
			close(release)
			require.NoError(t, <-done)
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE artist_id IS NOT NULL`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE receipt_id=? AND state='failed'`, receipt))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=? AND artist_id=2`, occurrence))
		})
	}
}

// TestStandaloneUnresolvedProfileIsolation keeps identical ambiguous names independently resolvable.
func TestStandaloneUnresolvedProfileIsolation(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 2, false))
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Private twin','ProfileImport:1',1);
 INSERT INTO artists(id) VALUES(2),(3),(4);
 INSERT INTO artist_aliases VALUES(2,'Private twin','ProfileImport:1',1),(3,'Private twin','ProfileImport:2',1),(4,'Private twin','ProfileImport:2',1)`)
	for _, profile := range []int32{1, 2} {
		receipts, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: profile, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(7000, 0), Snapshot: ingest.Snapshot{Title: "Shared spelling", Artist: "Private twin"}}}})
		require.NoError(t, err)
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, receipts[0].ReceiptID, "accepted")
	}
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM occurrences WHERE presented_title='Shared spelling'`))
	require.NoError(t, s.MergeArtists(t.Context(), 1, 2, false))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits c JOIN listens l ON l.track_id=c.occurrence_id WHERE l.profile_id=1 AND c.artist_id=2`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits c JOIN listens l ON l.track_id=c.occurrence_id WHERE l.profile_id=2 AND c.artist_id IS NULL`))
}

// TestStandaloneArtistUnknownOnReuse242 creates an unknown artist even for an older occurrence.
func TestStandaloneArtistUnknownOnReuse242(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	standaloneCreditFixture(t, s, 90, "Older unknown", 1)
	for i := range 2 {
		receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Unreleased", Artist: "Older unknown"}, 8000+int64(i)*10, "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, receipt, "accepted")
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artist_aliases WHERE alias='Older unknown'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=90 AND artist_id IS NOT NULL`))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id=90`))
	// A known exact artist on a different unresolved occurrence still needs an explicit link.
	standaloneCreditFixture(t, s, 91, "Older unknown", 1)
	receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Other title", Artist: "Older unknown"}, 8030, "")
	execSQL(t, s, `UPDATE occurrences SET presented_title='Other title' WHERE id=91`)
	resolveOccurrenceFixture(t, s, nil)
	requireReceiptState(t, s, receipt, "accepted")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrence_credits WHERE occurrence_id=91 AND artist_id IS NULL`))
}

// TestStandaloneRelinkedHomonymKeepsSong verifies later listens retain the explicit link.
func TestStandaloneRelinkedHomonymKeepsSong(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	first, err := s.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Twin"})
	require.NoError(t, err)
	_, err = s.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Twin"})
	require.NoError(t, err)
	for i := 0; i < 4; i++ {
		receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Solo", Artist: "Twin"}, 9000+int64(i)*100, "")
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, receipt, "accepted")
		if i == 1 {
			var occurrence int32
			require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence))
			require.NoError(t, s.LinkOccurrenceCredit(t.Context(), occurrence, 0, "Twin", first.ID))
		}
	}
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens WHERE listened_at>=9000`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(DISTINCT o.recording_id) FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.listened_at>=9000`))
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM listens l JOIN occurrence_credits c ON c.occurrence_id=l.track_id WHERE l.listened_at>=9000 AND c.artist_id=?`, first.ID))
}

// TestStandaloneCommonHomonymsAcrossProfiles preserves shared songs before and after linking.
func TestStandaloneCommonHomonymsAcrossProfiles(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprint("linked=", linked), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			require.NoError(t, s.SetIngestReview(t.Context(), 2, false))
			first, err := s.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Common Twin"})
			require.NoError(t, err)
			_, err = s.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Common Twin"})
			require.NoError(t, err)
			hear := func(profile int32, stamp int64) int32 {
				receipts, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: profile, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(stamp, 0), Snapshot: ingest.Snapshot{Title: "Shared tune", Artist: "Common Twin"}}}})
				require.NoError(t, err)
				resolveOccurrenceFixture(t, s, nil)
				requireReceiptState(t, s, receipts[0].ReceiptID, "accepted")
				var id int32
				require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipts[0].ReceiptID).Scan(&id))
				return id
			}
			occurrence := hear(1, 10000)
			if linked {
				require.NoError(t, s.LinkOccurrenceCredit(t.Context(), occurrence, 0, "Common Twin", first.ID))
			}
			require.Equal(t, occurrence, hear(2, 10100))
			if !linked {
				require.NoError(t, s.LinkOccurrenceCredit(t.Context(), occurrence, 0, "Common Twin", first.ID))
			}
			require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listens l JOIN occurrence_credits c ON c.occurrence_id=l.track_id WHERE l.track_id=? AND c.artist_id=?`, occurrence, first.ID))
		})
	}
}

// TestStandaloneProfileCandidatePrecedence keeps a private identity ahead of another profile's match.
func TestStandaloneProfileCandidatePrecedence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 2, false))
	execSQL(t, s, `INSERT INTO artists(id) VALUES(90); INSERT INTO artist_aliases VALUES(90,'Name','ProfileImport:1',1)`)
	var occurrences []int64
	for i, profile := range []int32{1, 2, 1, 2} {
		receipts, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: profile, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(11000+int64(i)*100, 0), Snapshot: ingest.Snapshot{Title: "Song", Artist: "Name"}}}})
		require.NoError(t, err)
		resolveOccurrenceFixture(t, s, nil)
		requireReceiptState(t, s, receipts[0].ReceiptID, "accepted")
		var id int64
		require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipts[0].ReceiptID).Scan(&id))
		occurrences = append(occurrences, id)
	}
	require.NotEqual(t, occurrences[0], occurrences[1])
	require.Equal(t, occurrences[0], occurrences[2])
	require.Equal(t, occurrences[1], occurrences[3])
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM listens WHERE listened_at>=11000`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens l JOIN occurrence_credits c ON c.occurrence_id=l.track_id JOIN artist_aliases a ON a.artist_id=c.artist_id WHERE l.listened_at>=11000 AND a.is_primary=1 AND a.source LIKE 'ProfileImport:%' AND a.source<>'ProfileImport:'||l.profile_id`))
}
