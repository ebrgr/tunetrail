package engine

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestArtistMergeListenBrainzIngestion checks that replaying an imported or ordinary primary name uses the surviving artist.
func TestArtistMergeListenBrainzIngestion(t *testing.T) {
	const sourceMBID = "11111111-2222-4333-8444-555555555555"
	for _, tc := range []struct {
		name, album, submittedMBID, destinationMBID, aliasSource string
	}{
		{name: "album track", album: "Fixture Album"},
		{name: "standalone track"},
		{name: "ordinary name on an album track", album: "Fixture Album", aliasSource: "Canonical"},
		{name: "ordinary name on a standalone track", aliasSource: "Canonical"},
		{name: "old MBID with empty destination MBID", album: "Fixture Album", submittedMBID: sourceMBID},
		{name: "old MBID with different destination MBID", album: "Fixture Album", submittedMBID: sourceMBID,
			destinationMBID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newProfileTestApp(t)
			ctx := t.Context()
			require.NoError(t, app.store.SetIngestReview(ctx, 1, false))
			aliasSource := tc.aliasSource
			if aliasSource == "" {
				aliasSource = "ProfileImport:1"
			}
			require.NoError(t, app.store.Exec(`INSERT INTO artists(id,musicbrainz_id) VALUES(10,?),(11,nullif(?,''));
				INSERT INTO artist_aliases VALUES(10,'Old Spelling',?,1),(11,'Preferred Spelling','User',1)`,
				sourceMBID, tc.destinationMBID, aliasSource))
			submit := func(stamp int) {
				t.Helper()
				artistMBIDs := "[]"
				if tc.submittedMBID != "" {
					artistMBIDs = fmt.Sprintf("[%q]", tc.submittedMBID)
				}
				body := fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{
					"artist_name":"Old Spelling","track_name":"Fixture Track","release_name":%q,
					"additional_info":{"artist_mbids":%s}}}]}`, stamp, tc.album, artistMBIDs)
				response := app.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				resolveFixtureHistory(t, app)
			}

			submit(1700000000)
			plan, err := app.store.PreviewCatalogMutation(ctx, db.CatalogPlan{Kind: "artist", Action: "merge", From: 10, To: 11})
			require.NoError(t, err)
			require.NoError(t, app.store.ApplyCatalogMutation(ctx, plan))
			submit(1700000300)

			count, err := app.store.Count(`SELECT count(*) FROM artists`)
			require.NoError(t, err)
			require.Equal(t, 1, count, "the old spelling must not recreate the source artist")
			count, err = app.store.Count(`SELECT count(*) FROM listens l WHERE l.profile_id=1 AND l.listened_at=1700000300
				AND (EXISTS (SELECT 1 FROM artist_tracks WHERE track_id=l.track_id AND artist_id=11 AND is_primary=1)
				 OR EXISTS (SELECT 1 FROM occurrence_credits WHERE occurrence_id=l.track_id AND artist_id=11 AND position=0))`)
			require.NoError(t, err)
			require.Equal(t, 1, count, "the new listen must credit the destination")
			count, err = app.store.Count(`SELECT count(*) FROM artists a JOIN artist_aliases aa ON aa.artist_id=a.id
				WHERE a.id=11 AND coalesce(a.musicbrainz_id,'')=? AND aa.alias='Preferred Spelling' AND aa.is_primary=1`, tc.destinationMBID)
			require.NoError(t, err)
			require.Equal(t, 1, count, "the destination must keep its primary name and MBID")
		})
	}
}
