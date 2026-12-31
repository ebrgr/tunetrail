package engine

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/stretchr/testify/require"
)

// TestNowPlayingFeaturedCredit checks the catalog artists associated with live playback: only the credits that
// the player lists. A guest written in the text stays there, as in the history (#152).
func TestNowPlayingFeaturedCredit(t *testing.T) {
	for _, tc := range []struct {
		name, artist, title, info string
		wantIDs                   []int32
	}{
		{"title brackets", "Host", "Song (feat. Florence and the Machine)", "", []int32{10}},
		{"title inline", "Host", "Song feat. Florence and the Machine", "", []int32{10}},
		{"artist brackets", "Host [feat. Florence and the Machine]", "Song", "", []int32{18}},
		{"artist inline", "Host feat. Florence and the Machine", "Song", "", []int32{18}},
		{"alias and ampersand", "Host", "Song (feat. Florence & the Machine)", "", []int32{10}},
		{"comma and ampersand", "Host", "Song (feat. Earth, Wind & Fire)", "", []int32{10}},
		{"unknown whole credit", "Host", "Song (feat. Kid Cudi and The Weeknd)", "", []int32{10}},
		{"band in longer credit", "Host", "Song (feat. Brandy, Florence and the Machine)", "", []int32{10}},
		{"foreign alias", "Host", "Song (feat. Kid Cudi & The Weeknd)", "", []int32{10}},
		{"foreign primary", "Host", "Song (feat. Kid Cudi, The Weeknd)", "", []int32{10}},
		{"own primary", "Host", "Song (feat. Kid Cudi · The Weeknd)", "", []int32{10}},
		{"explicit list", "Host", "Song (feat. Florence and the Machine)", `,"artist_names":["Host","Brandy"]`, []int32{10, 15}},
		{"unresolved artist MBID", "Host", "Song (feat. Florence and the Machine)", `,"artist_mbids":["bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"]`, []int32{10}},
		{"received MBID", "Host", "Song (feat. Florence and the Machine)", `,"artist_mbids":["aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"]`, []int32{10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			ctx := t.Context()
			require.NoError(t, a.store.Exec(`
				INSERT INTO artists(id,musicbrainz_id) VALUES(10,'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'),
					(11,NULL),(12,NULL),(13,NULL),(14,NULL),(15,NULL),(16,NULL),(17,NULL);
				INSERT INTO artist_aliases VALUES (10,'Host','User',1),
					(11,'Florence and the Machine','User',1),(11,'Florence & the Machine','User',0),
					(12,'Earth, Wind & Fire','User',1),(13,'Kid Cudi','User',1),(14,'The Weeknd','User',1),
					(15,'Brandy','User',1),(15,'Kid Cudi & The Weeknd','ProfileImport:2',0),
					(16,'Kid Cudi, The Weeknd','ProfileImport:2',1),(17,'Kid Cudi · The Weeknd','ProfileImport:1',1)`))
			body := fmt.Sprintf(`{"listen_type":"playing_now","payload":[{"track_metadata":{
				"artist_name":%q,"track_name":%q,"release_name":"Album",
				"additional_info":{"duration":180%s}}}]}`, tc.artist, tc.title, tc.info)
			response := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			a.settlePlayback(t)
			playing, err := listening.ReadNowPlaying(db.WithProfile(ctx, 1), a.store)
			require.NoError(t, err)
			require.True(t, playing.CurrentlyPlaying)
			require.Positive(t, playing.Track.ID)
			artists, err := a.store.GetArtistsForTrack(db.WithoutProfile(ctx), playing.Track.ID)
			require.NoError(t, err)
			var gotIDs []int32
			for _, artist := range artists {
				gotIDs = append(gotIDs, artist.ID)
			}
			require.ElementsMatch(t, tc.wantIDs, gotIDs)
			checkAlbumIdentityCounts(t, a, 1, 1, 0, 0)
		})
	}
}
