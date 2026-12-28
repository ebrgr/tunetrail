package engine

import (
	"fmt"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"

	"github.com/stretchr/testify/require"
)

// TestRemovedReads333 covers every retired read before profile resolution or authorization.
func TestRemovedReads333(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, private := range []bool{false, true} {
			t.Run(fmt.Sprintf("single=%t/private=%t", single, private), func(t *testing.T) {
				a := newProfileTestApp(t)
				if single {
					require.NoError(t, a.store.Exec("DELETE FROM listening_profiles WHERE id<>1"))
				}
				if private {
					require.NoError(t, a.store.Exec("UPDATE listening_profiles SET require_login=1"))
				}
				paths := []string{"/profiles/default/listens"}
				for _, prefix := range []string{"", "/profiles/default", "/profiles/missing"} {
					for _, path := range []string{"/top/artists", "/top/tracks", "/top/albums", "/listen-activity", "/now-playing"} {
						paths = append(paths, prefix+path)
					}
				}
				paths = append(paths, "/summary", "/search", "/first-activity")
				for _, kind := range []string{"artist", "album", "track"} {
					for _, suffix := range []string{"", "/interest", "/aliases"} {
						paths = append(paths, "/"+kind+"/1"+suffix)
					}
					if kind != "artist" {
						paths = append(paths, "/"+kind+"/1/artists")
					}
				}
				for _, path := range paths {
					for _, suffix := range []string{"", "/", "?period=all_time"} {
						for _, cookie := range []bool{false, true} {
							for _, key := range []string{"", "first-key", "invalid"} {
								for _, method := range []string{"GET", "HEAD"} {
									w := a.request(method, "/apis/tunetrail/v1"+path+suffix, "", key, cookie)
									require.Equal(t, 404, w.Code, path)
									require.Empty(t, w.Header().Get("Location"), path)
								}
							}
						}
					}
				}
			})
		}
	}
}

// TestBrowserPages333 proves document rendering and stable APIs survive the JSON retirement.
func TestBrowserPages333(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Browser 333", 1700000000), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	for _, path := range []string{"/", "/default", "/default/listens?period=all_time", "/default/rewind?year=2023", "/admin"} {
		w := a.request("GET", path, "", "", true)
		require.Equal(t, 200, w.Code, path)
		require.Contains(t, w.Header().Get("Content-Type"), "text/html")
		require.NotContains(t, w.Body.String(), "/apis/web/v1", path)
	}
	// The old unscoped document keeps its profile-selection redirect.
	require.NoError(t, a.store.Exec("DELETE FROM listening_profiles WHERE id<>1"))
	w := a.request("GET", "/listens", "", "", true)
	require.Equal(t, 302, w.Code)
	require.Equal(t, "/default/listens", w.Header().Get("Location"))
	require.Contains(t, a.request("GET", "/default/listens?period=all_time", "", "", true).Body.String(), "Browser 333")
	for _, path := range []string{"/apis/tunetrail/v1/profiles", "/apis/tunetrail/v1/profiles/default", "/apis/tunetrail/v1/config", "/apis/tunetrail/v1/health", "/apis/tunetrail/v1/profiles/default/stats", "/apis/listenbrainz/1/user/default/listens", "/apis/tunetrail/v1/listens?period=all_time", "/apis/tunetrail/v1/stats?period=all_time"} {
		response := a.request("GET", path, "", "first-key", true)
		require.Equal(t, 200, response.Code, path)
	}
}

// TestUndatedHistory333 keeps local totals visible while proving the upstream dated-history boundary.
func TestUndatedHistory333(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Undated 333", 1700000000), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	require.NoError(t, a.store.Exec("UPDATE listens SET listened_at=100 WHERE profile_id=1"))
	require.EqualValues(t, 1, getJSON(t, a, "/apis/tunetrail/v1/profiles/default/stats?period=all_time")["listen_count"])
	require.EqualValues(t, 0, getJSON(t, a, "/apis/listenbrainz/1/user/default/listen-count")["payload"].(map[string]any)["count"])
	require.Empty(t, getJSON(t, a, "/apis/listenbrainz/1/user/default/listens")["payload"].(map[string]any)["listens"])
	require.Equal(t, 204, a.request("GET", "/apis/listenbrainz/1/stats/user/default/listening-activity?range=all_time", "", "", false).Code)
	require.Contains(t, a.request("GET", "/default/listens?period=all_time", "", "", false).Body.String(), "Undated 333")
}

// TestRetainedCatalog333 keeps entity graphs, aliases and credits on their browser pages.
func TestRetainedCatalog333(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Catalog 333", 1700000000), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	for _, kind := range []string{"artist", "album", "track"} {
		var id int32
		table := map[string]string{"artist": "artists", "album": "releases", "track": "tracks"}[kind]
		require.NoError(t, a.store.QueryRow("SELECT id FROM "+table+" LIMIT 1").Scan(&id))
		path := fmt.Sprintf("/default/%s/%d", kind, id)
		w := a.request("GET", path, "", "", false)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `data-listen-count="1"`)
		require.Contains(t, w.Body.String(), "Interest values")
		edit := a.request("GET", fmt.Sprintf("/default/manage/%s/%d/edit", kind, id), "", "", true)
		require.Equal(t, 200, edit.Code)
		require.Contains(t, edit.Body.String(), "Shared Artist")
		// Aliases and credits remain scoped in the store used by edit forms.
		for _, profile := range []int32{1, 2} {
			ctx := db.WithProfile(t.Context(), profile)
			var err error
			var count int
			switch kind {
			case "artist":
				items, e := a.store.GetAllArtistAliases(ctx, id)
				count, err = len(items), e
			case "album":
				items, e := a.store.GetAllAlbumAliases(ctx, id)
				count, err = len(items), e
			case "track":
				items, e := a.store.GetAllTrackAliases(ctx, id)
				count, err = len(items), e
			}
			if profile == 1 {
				require.NoError(t, err)
				require.Positive(t, count)
			} else {
				require.ErrorIs(t, err, db.ErrNotFound)
			}
			if kind != "artist" {
				if kind == "album" {
					items, e := a.store.GetArtistsForAlbum(ctx, id)
					count, err = len(items), e
				} else {
					items, e := a.store.GetArtistsForTrack(ctx, id)
					count, err = len(items), e
				}
				if profile == 1 {
					require.NoError(t, err)
					require.Positive(t, count)
				} else {
					require.ErrorIs(t, err, db.ErrNotFound)
				}
			}
		}
	}
}
