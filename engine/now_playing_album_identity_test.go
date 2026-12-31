package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// submitAlbumIdentity sends the same metadata through live playback and receipt admission.
func submitAlbumIdentity(t *testing.T, a *profileTestApp, kind, album, track string, at int64, artists ...string) {
	t.Helper()
	names, err := json.Marshal(artists)
	require.NoError(t, err)
	body := fmt.Sprintf(`{"listen_type":%q,"payload":[{"listened_at":%d,"track_metadata":{"artist_name":%q,"track_name":%q,"release_name":%q,"additional_info":{"artist_names":%s,"duration":180}}}]}`,
		kind, at, strings.Join(artists, ", "), track, album, names)
	w := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	if kind == "single" {
		resolveFixtureHistory(t, a)
	}
	a.settlePlayback(t)
}

// checkAlbumIdentityCounts checks each column of the issue's reproduction table.
func checkAlbumIdentityCounts(t *testing.T, a *profileTestApp, albums, tracks, listens, pending int) {
	t.Helper()
	for query, want := range map[string]int{
		"SELECT count(*) FROM releases":                                     albums,
		"SELECT count(*) FROM tracks":                                       tracks,
		"SELECT count(*) FROM listens":                                      listens,
		"SELECT count(*) FROM ingest_events WHERE state='pending_identity'": pending,
	} {
		got, err := a.store.Count(query)
		require.NoError(t, err)
		require.Equal(t, want, got, query)
	}
}

// TestAlbumIdentity88OldName repeats the rename table and the equivalent merge sequence.
func TestAlbumIdentity88OldName(t *testing.T) {
	for _, mutation := range []string{"rename", "merge"} {
		t.Run(mutation, func(t *testing.T) {
			a := newProfileTestApp(t)
			ctx := t.Context()
			initial := "Old Album"
			if mutation == "merge" {
				initial = "Better Album"
			}
			submitAlbumIdentity(t, a, "playing_now", initial, "Song", 0, "Host")
			submitAlbumIdentity(t, a, "single", initial, "Song", 1700000000, "Host")
			checkAlbumIdentityCounts(t, a, 1, 1, 1, 0)

			const albumID int32 = 1
			if mutation == "rename" {
				require.NoError(t, a.store.SaveAlbumAliases(ctx, albumID, []string{"Better Album"}, "User"))
				require.NoError(t, a.store.SetPrimaryAlbumAlias(ctx, albumID, "Better Album"))
			} else {
				// The source has no linked receipts, so the merge can keep the listened track in place.
				source, err := a.store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Old Album", ArtistIDs: []int32{1}})
				require.NoError(t, err)
				require.NoError(t, a.store.MergeAlbums(ctx, source.ID, albumID, false))
			}

			submitAlbumIdentity(t, a, "playing_now", "Old Album", "Song", 0, "Host")
			checkAlbumIdentityCounts(t, a, 1, 1, 1, 0)
			submitAlbumIdentity(t, a, "single", "Old Album", "Song", 1700000200, "Host")
			checkAlbumIdentityCounts(t, a, 1, 1, 2, 0)
		})
	}
}

// TestAlbumIdentity88GuestFirst reverses credit order between consecutive tracks.
func TestAlbumIdentity88GuestFirst(t *testing.T) {
	a := newProfileTestApp(t)
	submitAlbumIdentity(t, a, "playing_now", "Host Album", "Opener", 0, "Host")
	submitAlbumIdentity(t, a, "single", "Host Album", "Opener", 1700000000, "Host")
	checkAlbumIdentityCounts(t, a, 1, 1, 1, 0)
	submitAlbumIdentity(t, a, "playing_now", "Host Album", "Duet", 0, "Guest", "Host")
	checkAlbumIdentityCounts(t, a, 1, 2, 1, 0)
	submitAlbumIdentity(t, a, "single", "Host Album", "Duet", 1700000200, "Guest", "Host")
	checkAlbumIdentityCounts(t, a, 1, 2, 2, 0)
}

// TestAlbumIdentity88PrimaryAndTie distinguishes a unique primary match from a real tie.
func TestAlbumIdentity88PrimaryAndTie(t *testing.T) {
	for _, kind := range []string{"album", "track", "tie"} {
		t.Run(kind, func(t *testing.T) {
			a := newProfileTestApp(t)
			ctx := t.Context()
			submitAlbumIdentity(t, a, "playing_now", "Other Album", "Other Song", 0, "Host")
			album, albums := int32(1), 1
			if kind != "track" {
				other, err := a.store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Other Album", ArtistIDs: []int32{1}})
				require.NoError(t, err)
				album, albums = other.ID, 2
				if kind == "album" {
					require.NoError(t, a.store.SaveAlbumAliases(ctx, 1, []string{"Renamed Album"}, "User"))
					require.NoError(t, a.store.SetPrimaryAlbumAlias(ctx, 1, "Renamed Album"))
				}
			} else {
				require.NoError(t, a.store.SaveTrackAliases(ctx, 1, []string{"Renamed Song"}, "User"))
				require.NoError(t, a.store.SetPrimaryTrackAlias(ctx, 1, "Renamed Song"))
			}
			track, err := a.store.SaveTrack(ctx, db.SaveTrackOpts{AlbumID: album, Title: "Other Song", ArtistIDs: []int32{1}})
			require.NoError(t, err)
			// End the first playback: a repeat of it would keep its track (#102).
			require.True(t, listening.ClearNowPlaying(1, ""))
			submitAlbumIdentity(t, a, "playing_now", "Other Album", "Other Song", 0, "Host")
			playing := playingState333(t, a, 1)
			require.Equal(t, true, playing["currently_playing"])
			shown := playing["track"].(map[string]any)
			require.Equal(t, "Other Song", shown["title"])
			submitAlbumIdentity(t, a, "single", "Other Album", "Other Song", 1700000000, "Host")
			if kind == "tie" {
				checkAlbumIdentityCounts(t, a, 2, 2, 0, 1)
				require.Zero(t, shown["id"])

				// A different, unknown track replaces the unlinked notice without creating catalog rows.
				submitAlbumIdentity(t, a, "playing_now", "Other Album", "Unlinked Song", 0, "Host")
				checkAlbumIdentityCounts(t, a, 2, 2, 0, 1)
				w := a.request(http.MethodGet, "/apis/listenbrainz/1/user/default/playing-now", "", "first-key", false)
				require.Equal(t, http.StatusOK, w.Code)
				require.JSONEq(t, `{"payload":{"count":1,"user_id":"default","playing_now":true,"listens":[{"user_name":"default","playing_now":true,"track_metadata":{"artist_name":"Host","track_name":"Unlinked Song","release_name":"Other Album","additional_info":{"artist_names":["Host"],"duration":180}}}]}}`, w.Body.String())
				return
			}
			checkAlbumIdentityCounts(t, a, albums, 2, 1, 0)
			require.EqualValues(t, track.ID, shown["id"])
			var listenedTrack int32
			require.NoError(t, a.store.QueryRow("SELECT track_id FROM listens").Scan(&listenedTrack))
			require.Equal(t, track.ID, listenedTrack)
		})
	}
}

// TestAlbumIdentity88IgnoresIneligibleAliases checks artist and profile fences in both paths.
func TestAlbumIdentity88IgnoresIneligibleAliases(t *testing.T) {
	for _, tc := range []struct {
		name, kind, artist string
		owner              int32
		wantAlbums         int
	}{
		{"different artist live", "playing_now", "Guest", 0, 2},
		{"different artist history", "single", "Guest", 0, 2},
		{"foreign alias live", "playing_now", "Host", 2, 2},
		{"foreign alias history", "single", "Host", 2, 2},
		{"own secondary alias live", "playing_now", "Host", 1, 2},
		{"own secondary alias history", "single", "Host", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			submitAlbumIdentity(t, a, "playing_now", "Original Album", "Song", 0, "Host")
			ctx := t.Context()
			if tc.owner > 0 {
				ctx = db.WithImportedCatalog(ctx, tc.owner)
			}
			require.NoError(t, a.store.SaveAlbumAliases(ctx, 1, []string{"Alias Album"}, "User"))
			submitAlbumIdentity(t, a, tc.kind, "Alias Album", "Song", 1700000000, tc.artist)
			listens := 0
			if tc.kind == "single" {
				listens = 1
			}
			checkAlbumIdentityCounts(t, a, tc.wantAlbums, tc.wantAlbums, listens, 0)
		})
	}
}

// TestAlbumIdentity88ReceivedMBIDs keeps a release that MusicBrainz confirms ahead of primary names.
// Without the confirmation the names decide, as in the history (#152).
func TestAlbumIdentity88ReceivedMBIDs(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(fmt.Sprint(confirmed), func(t *testing.T) { testReceivedMBIDs88(t, confirmed) })
	}
}

func testReceivedMBIDs88(t *testing.T, confirmed bool) {
	// The existing IDs point to the album and track whose submitted names are secondary.
	release, recording := uuid.New(), uuid.New()
	caller, want := &mbz.MbzMockCaller{}, 2
	if confirmed {
		want = 1
		caller.Releases = map[uuid.UUID]*mbz.MusicBrainzRelease{release: {ID: release.String(), Title: "Alias Album"}}
	}
	a := newProfileTestAppWith(t, caller)
	ctx := t.Context()
	submitAlbumIdentity(t, a, "playing_now", "Original Album", "Original Song", 0, "Host")
	require.NoError(t, a.store.SaveAlbumAliases(ctx, 1, []string{"Alias Album"}, "User"))
	require.NoError(t, a.store.SaveTrackAliases(ctx, 1, []string{"Alias Song"}, "User"))
	require.NoError(t, a.store.UpdateAlbum(ctx, db.UpdateAlbumOpts{ID: 1, MusicBrainzID: release}))
	require.NoError(t, a.store.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 1, MusicBrainzID: recording}))
	other, err := a.store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Alias Album", ArtistIDs: []int32{1}})
	require.NoError(t, err)
	require.NotZero(t, other.ID)
	submitAlbumIdentity(t, a, "playing_now", "Alias Album", "Alias Song", 0, "Host")
	require.True(t, listening.ClearNowPlaying(1, ""))
	body := fmt.Sprintf(`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"Host","track_name":"Alias Song","release_name":"Alias Album","additional_info":{"release_mbid":%q,"recording_mbid":%q,"duration":180}}}]}`, release, recording)
	w := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	a.settlePlayback(t)
	shown := playingState333(t, a, 1)["track"].(map[string]any)
	require.EqualValues(t, want, shown["id"])
	require.EqualValues(t, want, shown["album_id"])
	checkAlbumIdentityCounts(t, a, 2, 2, 0, 0)
}
