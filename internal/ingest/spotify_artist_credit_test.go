package ingest

import (
	"encoding/json"
	"testing"

	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/stretchr/testify/require"
)

// TestSnapshotSplitsCommaJoinedCreditOnMatchingSpotifyIDs protects the snapshot
// from turning a multi-artist credit with one Spotify ID per name into one artist.
func TestSnapshotSplitsCommaJoinedCreditOnMatchingSpotifyIDs(t *testing.T) {
	var item listenbrainz.LbzSubmitListenPayload
	require.NoError(t, json.Unmarshal([]byte(`{"listened_at":1780000000,"track_metadata":{"artist_name":"A, B","track_name":"Intro","additional_info":{"spotify_artist_ids":["s1","s2"]}}}`), &item))
	snapshot := ListenBrainzSnapshot(item.TrackMeta)
	require.Equal(t, []string{"A", "B"}, snapshot.ArtistNames)
	require.Equal(t, "A, B", snapshot.Artist)
}

// TestSnapshotKeepsWholeArtistWithoutMatchingSpotifyIDs protects credits like
// "Tyler, The Creator" from the guarded split: without two matching IDs the
// received artist_name remains the single observed credit.
func TestSnapshotKeepsWholeArtistWithoutMatchingSpotifyIDs(t *testing.T) {
	for _, tc := range []struct {
		name, artist, info string
	}{
		{"single ID", "Tyler, The Creator", `{"spotify_artist_ids":["s1"]}`},
		{"no IDs", "Tyler, The Creator", `{}`},
		{"count mismatch", "Earth, Wind & Fire, Foo", `{"spotify_artist_ids":["s1","s2"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var item listenbrainz.LbzSubmitListenPayload
			require.NoError(t, json.Unmarshal([]byte(`{"listened_at":1780000000,"track_metadata":{"artist_name":"`+tc.artist+`","track_name":"Intro","additional_info":`+tc.info+`}}`), &item))
			snapshot := ListenBrainzSnapshot(item.TrackMeta)
			require.Empty(t, snapshot.ArtistNames)
			require.Equal(t, tc.artist, snapshot.Artist)
		})
	}
}
