package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestSubmitListenSplitsCommaJoinedCreditWithSpotifyIDs protects the live
// submission path: one Spotify ID per comma-separated name yields one artist
// per name, while a single ID keeps credits like "Tyler, The Creator" whole.
func TestSubmitListenSplitsCommaJoinedCreditWithSpotifyIDs(t *testing.T) {
	a := newProfileTestApp(t)
	ts := time.Now().Add(-time.Hour).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens",
		fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{"artist_name":"A, B","track_name":"Intro","release_name":"Split Album","additional_info":{"spotify_artist_ids":["s1","s2"],"duration":180}}}]}`, ts),
		"first-key", false).Code)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens",
		fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{"artist_name":"Tyler, The Creator","track_name":"Flower Boy","release_name":"Whole Album","additional_info":{"spotify_artist_ids":["s1"],"duration":180}}}]}`, ts-10),
		"first-key", false).Code)
	resolveFixtureHistory(t, a)

	split, err := a.store.Count(`SELECT count(*) FROM artist_tracks at
		JOIN tracks t ON t.id=at.track_id
		JOIN track_aliases ta ON ta.track_id=t.id AND ta.alias='Intro' AND ta.is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 2, split)
	for _, name := range []string{"A", "B"} {
		n, err := a.store.Count(`SELECT count(*) FROM artist_aliases WHERE alias=? AND is_primary=1`, name)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}

	whole, err := a.store.Count(`SELECT count(*) FROM artist_tracks at
		JOIN tracks t ON t.id=at.track_id
		JOIN track_aliases ta ON ta.track_id=t.id AND ta.alias='Flower Boy' AND ta.is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 1, whole)
	n, err := a.store.Count(`SELECT count(*) FROM artist_aliases WHERE alias='Tyler, The Creator' AND is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = a.store.Count(`SELECT count(*) FROM artist_aliases WHERE alias='Tyler'`)
	require.NoError(t, err)
	require.Zero(t, n)
}

// TestSubmitPlayingNowSplitsCommaJoinedCreditWithSpotifyIDs protects the
// now-playing path: the eager catalog association uses the same guarded split.
func TestSubmitPlayingNowSplitsCommaJoinedCreditWithSpotifyIDs(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens",
		`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"A, B","track_name":"Now Song","release_name":"Now Album","additional_info":{"spotify_artist_ids":["s1","s2"],"duration":180}}}]}`,
		"first-key", false).Code)
	a.settlePlayback(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens",
		`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"Tyler, The Creator","track_name":"Now Flower","release_name":"Whole Album","additional_info":{"spotify_artist_ids":["s1"],"duration":180}}}]}`,
		"first-key", false).Code)
	a.settlePlayback(t)

	split, err := a.store.Count(`SELECT count(*) FROM artist_tracks at
		JOIN tracks t ON t.id=at.track_id
		JOIN track_aliases ta ON ta.track_id=t.id AND ta.alias='Now Song' AND ta.is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 2, split)
	whole, err := a.store.Count(`SELECT count(*) FROM artist_tracks at
		JOIN tracks t ON t.id=at.track_id
		JOIN track_aliases ta ON ta.track_id=t.id AND ta.alias='Now Flower' AND ta.is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 1, whole)
	n, err := a.store.Count(`SELECT count(*) FROM artist_aliases WHERE alias='Tyler, The Creator' AND is_primary=1`)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = a.store.Count(`SELECT count(*) FROM artist_aliases WHERE alias='Tyler'`)
	require.NoError(t, err)
	require.Zero(t, n)
}
