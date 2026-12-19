package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestStandaloneMerge244 covers discovery, both directions and cleanup without changing releases.
func TestStandaloneMerge244(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, identified := range []bool{false, true} {
			name := "album-to-standalone"
			if reverse {
				name = "standalone-to-album"
			}
			if identified {
				name += "-two-mbids"
			}
			t.Run(name, func(t *testing.T) {
				s := mergeFixture(t)
				ctx := db.WithProfile(t.Context(), 1)
				execSQL(t, s, `INSERT INTO recordings(id) VALUES(90);
                    INSERT INTO occurrences(id,recording_id,presented_title) VALUES(90,90,'One');
                    INSERT INTO occurrence_credits VALUES(90,0,'One',1);
                    INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,90,101),(2,90,102)`)
				if identified {
					execSQL(t, s, `UPDATE recordings SET musicbrainz_id='fa000000-0000-4000-8000-000000000001' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1);
                        UPDATE recordings SET musicbrainz_id='fa000000-0000-4000-8000-000000000002' WHERE id=90`)
				}
				found, err := s.SearchTracks(ctx, "One")
				require.NoError(t, err)
				require.Len(t, found, 2)
				require.EqualValues(t, 90, found[1].ID)
				require.Zero(t, found[1].AlbumID)
				require.NotEmpty(t, found[1].Artists)
				from, to := int32(1), int32(90)
				if reverse {
					from, to = to, from
				}
				original := recordingOf(t, s, 90)
				request := db.CatalogPlan{Action: "merge", Kind: "track", From: from, To: to,
					ClearSourceMBID: identified && reverse, ClearDestinationMBID: identified && !reverse}
				plan, err := s.PreviewCatalogMutation(t.Context(), request)
				require.NoError(t, err)
				require.NoError(t, s.ApplyCatalogMutation(t.Context(), plan))
				require.Equal(t, recordingOf(t, s, 1), recordingOf(t, s, 90))
				require.Equal(t, 6, scalar(t, s, `SELECT count(*) FROM listens`))
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM occurrences WHERE id=90 AND release_id IS NULL`))
				ranking, err := s.GetTopTracksPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 20, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
				require.NoError(t, err)
				require.Len(t, ranking.Items, 2)
				require.EqualValues(t, 2, ranking.Items[0].Item.ListenCount)
				require.NotEmpty(t, ranking.Items[0].Item.Artists)
				require.ErrorIs(t, s.ApplyCatalogMutation(t.Context(), plan), db.ErrConflict)
				require.NoError(t, s.UndoTrackMerge(t.Context(), from, to))
				require.Equal(t, original, recordingOf(t, s, 90))
				require.NotEqual(t, recordingOf(t, s, 1), recordingOf(t, s, 90))
				if identified {
					require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id='fa000000-0000-4000-8000-000000000002'`))
				}
				// Profile-scoped discovery cannot expose a standalone occurrence heard only elsewhere.
				execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=90`)
				found, err = s.SearchTracks(ctx, "One")
				require.NoError(t, err)
				require.Len(t, found, 1)
			})
		}
	}
}

// TestSharedStandaloneDestination244 leaves siblings and their declared ID out of destination cleanup.
func TestSharedStandaloneDestination244(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	ctx := t.Context()
	wrong := "fa000000-0000-4000-8000-0000000000aa"
	song := standaloneOccurrence(t, s, "Song", wrong, 500, "song")
	sibling := standaloneOccurrence(t, s, "Other song", wrong, 501, "sibling")
	client, item := provenRelease("Song")
	receipt := admitOccurrenceFixture(t, s, item, 502, "album")
	resolveOccurrenceFixture(t, s, client)
	album := int32(scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt))
	original := recordingOf(t, s, song)
	require.Equal(t, original, recordingOf(t, s, sibling))
	request := db.CatalogPlan{Action: "merge", Kind: "track", From: album, To: int32(song), ClearDestinationMBID: true}
	plan, err := s.PreviewCatalogMutation(ctx, request)
	require.NoError(t, err)
	// A caller cannot toggle the side to clear on an already reviewed plan.
	tampered := plan
	tampered.ClearDestinationMBID = false
	require.ErrorIs(t, s.ApplyCatalogMutation(ctx, tampered), db.ErrConflict)
	require.NoError(t, s.ApplyCatalogMutation(ctx, plan))
	require.Equal(t, recordingOf(t, s, int64(album)), recordingOf(t, s, song))
	require.Equal(t, original, recordingOf(t, s, sibling))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id=?`, original, wrong))
	require.NoError(t, s.UndoTrackMerge(ctx, album, int32(song)))
	require.NotEqual(t, original, recordingOf(t, s, song), "undo keeps the explicit separation and MBID cleanup")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM recordings WHERE id=? AND musicbrainz_id IS NULL`, recordingOf(t, s, song)))
	require.Equal(t, original, recordingOf(t, s, sibling))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events e JOIN occurrences o ON o.id=e.occurrence_id WHERE o.id=? AND e.recording_id=o.recording_id`, song))
	_, err = s.PreviewCatalogMutation(ctx, db.CatalogPlan{Action: "merge", Kind: "track", From: int32(song), To: album, ClearDestinationMBID: true})
	require.ErrorIs(t, err, db.ErrInvalidInput, "cleanup cannot clear an album's recording")
}

// TestTrackSearchRelevance244 keeps late exact and prefix titles ahead of over fifty partial matches.
func TestTrackSearchRelevance244(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `WITH RECURSIVE ids(n) AS (
        SELECT 100 UNION ALL SELECT n+1 FROM ids WHERE n<159
    ) INSERT INTO recordings(id) SELECT n FROM ids;
    INSERT INTO recordings(id) VALUES(200),(201);
    INSERT INTO occurrences(id,recording_id,presented_title)
        SELECT id,id,'The Needle '||id FROM recordings WHERE id BETWEEN 100 AND 159;
    INSERT INTO occurrences(id,recording_id,presented_title)
        VALUES(200,200,'nEeDlE'),(201,201,'NEEDLE live');
    INSERT INTO listens(profile_id,track_id,listened_at)
        SELECT 1,id,100 FROM occurrences WHERE id>=100`)
	for _, profile := range []int32{0, 1} {
		tracks, err := s.SearchTracks(db.WithProfile(t.Context(), profile), "needle")
		require.NoError(t, err)
		require.Len(t, tracks, 8)
		require.EqualValues(t, 200, tracks[0].ID, "case-insensitive exact title survives the SQL limit and ranks first")
		require.EqualValues(t, 201, tracks[1].ID, "prefix titles precede substring titles")
		for i, track := range tracks[2:] {
			require.EqualValues(t, 100+i, track.ID, "equal relevance is ordered by occurrence ID")
		}
	}
}

// TestTrackSearchSimilarity244 keeps exact and prefix groups ahead of fuzzy-ranked substring matches.
func TestTrackSearchSimilarity244(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(100),(101),(102),(103),(104);
        INSERT INTO occurrences(id,recording_id,presented_title) VALUES
        (100,100,'A Needle'),(101,101,'Another Needle'),(102,102,'Needle'),(103,103,'Needle live'),(104,104,'Another Needle');
        INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,id,100 FROM occurrences WHERE id>=100`)
	require.Greater(t, fuzzyScore("Needle", "Another Needle"), fuzzyScore("Needle", "A Needle"))
	tracks, err := s.SearchTracks(db.WithProfile(t.Context(), 1), "Needle")
	require.NoError(t, err)
	require.Len(t, tracks, 5)
	for i, id := range []int32{102, 103, 101, 104, 100} {
		require.Equal(t, id, tracks[i].ID, "group, descending fuzzy score, then ID")
	}
}

// TestTrackSearchAccentedCase244 promotes accented exact and prefix titles among the bounded candidates.
func TestTrackSearchAccentedCase244(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(100),(101),(102);
        INSERT INTO occurrences(id,recording_id,presented_title) VALUES
        (100,100,'Ouça Até o Fim'),(101,101,'Até o Fim (ao vivo)'),(102,102,'Até o Fim');
        INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,id,100 FROM occurrences WHERE id>=100`)
	for _, query := range []string{"ATÉ O FIM", "até o fim", "Até o Fim"} {
		tracks, err := s.SearchTracks(db.WithProfile(t.Context(), 1), query)
		require.NoError(t, err)
		require.Len(t, tracks, 3, query)
		for i, id := range []int32{102, 101, 100} {
			require.Equal(t, id, tracks[i].ID, query)
		}
	}
}

// TestTrackSearchGlobLiterals244 keeps glob punctuation literal when admitting accented case variants.
func TestTrackSearchGlobLiterals244(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(100),(101);
        INSERT INTO occurrences(id,recording_id,presented_title) VALUES
        (100,100,'Até [o]? * Fim'),(101,101,'Até outro Fim');
        INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,id,100 FROM occurrences WHERE id>=100`)
	tracks, err := s.SearchTracks(db.WithProfile(t.Context(), 1), "ATÉ [O]? * FIM")
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	require.EqualValues(t, 100, tracks[0].ID)
}
