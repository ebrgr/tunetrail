package engine

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/stretchr/testify/require"
)

// TestFeaturedCreditIdentity compares the artist IDs reached by both submission paths.
func TestFeaturedCreditIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, artist, title, info string
		wantIDs                   []int32
	}{
		{"title brackets", "Host", "Song (feat. Florence and the Machine)", "", []int32{10, 11}},
		{"live playback first", "Host", "Song (feat. Florence and the Machine)", "", []int32{10, 11}},
		{"title inline", "Host", "Song feat. Florence and the Machine", "", []int32{10, 11}},
		{"artist brackets", "Host [feat. Florence and the Machine]", "Song", "", []int32{10, 11}},
		{"artist inline", "Host feat. Florence and the Machine", "Song", "", []int32{10, 11}},
		{"alias and ampersand", "Host", "Song (feat. Florence & the Machine)", "", []int32{10, 11}},
		{"comma and ampersand", "Host", "Song (feat. Earth, Wind & Fire)", "", []int32{10, 12}},
		{"unknown whole credit", "Host", "Song (feat. Kid Cudi and The Weeknd)", "", []int32{10, 13, 14}},
		{"band in longer credit", "Host", "Song (feat. Brandy, Florence and the Machine)", "", []int32{10, 11, 15}},
		{"foreign alias", "Host", "Song (feat. Kid Cudi & The Weeknd)", "", []int32{10, 13, 14}},
		{"foreign primary", "Host", "Song (feat. Kid Cudi, The Weeknd)", "", []int32{10, 13, 14}},
		{"own primary", "Host", "Song (feat. Kid Cudi · The Weeknd)", "", []int32{10, 17}},
		{"explicit list", "Host", "Song (feat. Florence and the Machine)", `,"artist_names":["Host","Brandy"]`, []int32{10, 15}},
		{"received MBID", "Host", "Song (feat. Florence and the Machine)", `,"artist_mbids":["aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"]`, []int32{10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			ctx := t.Context()
			require.NoError(t, a.store.SetIngestReview(ctx, 1, false))
			require.NoError(t, a.store.Exec(`
				INSERT INTO artists(id,musicbrainz_id) VALUES(10,'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'),
					(11,NULL),(12,NULL),(13,NULL),(14,NULL),(15,NULL),(16,NULL),(17,NULL);
				INSERT INTO artist_aliases VALUES (10,'Host','User',1),
					(11,'Florence and the Machine','User',1),(11,'Florence & the Machine','User',0),
					(12,'Earth, Wind & Fire','User',1),(13,'Kid Cudi','User',1),(14,'The Weeknd','User',1),
					(15,'Brandy','User',1),(15,'Kid Cudi & The Weeknd','ProfileImport:2',0),
					(16,'Kid Cudi, The Weeknd','ProfileImport:2',1),(17,'Kid Cudi · The Weeknd','ProfileImport:1',1)`))
			// Check historical parsing before live playback can establish catalog credits.
			order := []string{"single", "playing_now"}
			if tc.name == "live playback first" {
				order = []string{"playing_now", "single"}
			}
			for _, kind := range order {
				stamp := int64(1700000000)
				if kind == "playing_now" {
					stamp = 0
				}
				body := fmt.Sprintf(`{"listen_type":%q,"payload":[{"listened_at":%d,
					"track_metadata":{"artist_name":%q,"track_name":%q,"release_name":"Album",
					"additional_info":{"duration":180%s}}}]}`, kind, stamp, tc.artist, tc.title, tc.info)
				response := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				if kind == "single" {
					resolveFixtureHistory(t, a)
				}
			}
			var storedTrack int32
			require.NoError(t, a.store.QueryRow("SELECT track_id FROM listens").Scan(&storedTrack))
			playing, err := listening.ReadNowPlaying(db.WithProfile(ctx, 1), a.store)
			require.NoError(t, err)
			require.True(t, playing.CurrentlyPlaying)
			require.Equal(t, storedTrack, playing.Track.ID)
			artists, err := a.store.GetArtistsForTrack(db.WithoutProfile(ctx), storedTrack)
			require.NoError(t, err)
			var gotIDs []int32
			for _, artist := range artists {
				gotIDs = append(gotIDs, artist.ID)
			}
			require.ElementsMatch(t, tc.wantIDs, gotIDs)
			checkAlbumIdentityCounts(t, a, 1, 1, 1, 0)
		})
	}
}
