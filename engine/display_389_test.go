package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	displayPath389      = "/apis/tunetrail/v1/display"
	displayCoverPath389 = "/apis/tunetrail/v1/display/cover"
)

// state389 reads one display poll and decodes its JSON body.
func state389(t *testing.T, a *profileTestApp, query, key string) map[string]any {
	t.Helper()
	w := a.request("GET", displayPath389+"?"+query, "", key, false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	var state map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &state))
	return state
}

// play389 submits a playing_now notification for the default profile.
func play389(t *testing.T, a *profileTestApp, track string) {
	t.Helper()
	w := a.request("POST", "/apis/listenbrainz/1/submit-listens", playingBody189(track, 0, 180), "first-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	a.settlePlayback(t)
}

// makePrivate389 requires a credential for reads of the default profile.
func makePrivate389(t *testing.T, a *profileTestApp) {
	t.Helper()
	private := true
	p, err := a.store.GetListeningProfileByID(context.Background(), 1)
	require.NoError(t, err)
	require.NoError(t, a.store.UpdateListeningProfile(context.Background(), p.ID, p.DisplayName, nil, &private))
}

// TestDisplayPublicProfile389 covers the keyless poll, the unchanged token and the idle state.
func TestDisplayPublicProfile389(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, map[string]any{"token": "none", "playing": false}, state389(t, a, "user=default", ""))
	w := a.request("GET", displayPath389+"?user=default&since=none", "", "", false)
	require.Equal(t, 204, w.Code)
	require.Empty(t, w.Body.String())
	require.Equal(t, 404, a.request("GET", displayCoverPath389+"?user=default", "", "", false).Code)

	play389(t, a, "Song 389")
	state := state389(t, a, "user=default&since=none", "")
	require.Equal(t, true, state["playing"])
	require.Equal(t, "Song 389", state["trackName"])
	require.Equal(t, "Artist 189", state["artistName"])
	require.Equal(t, "Album 189", state["albumName"])
	require.EqualValues(t, 180, state["duration"])
	require.NotZero(t, state["startedAt"])
	// The fixture release has no artwork: no URL and no placeholder.
	require.NotContains(t, state, "imageUrl")
	cover := a.request("GET", displayCoverPath389+"?user=default", "", "", false)
	require.Equal(t, 404, cover.Code)
	require.NotContains(t, cover.Header().Get("Content-Type"), "svg")

	token := url.QueryEscape(state["token"].(string))
	require.Equal(t, 204, a.request("GET", displayPath389+"?user=default&since="+token, "", "", false).Code)
	play389(t, a, "Other 389")
	require.Equal(t, "Other 389", state389(t, a, "user=default&since="+token, "")["trackName"])
}

// TestDisplayPrivateProfile389 allows only the profile's own keys and hides every denial alike.
func TestDisplayPrivateProfile389(t *testing.T) {
	a := newProfileTestApp(t)
	play389(t, a, "Song 389")
	makePrivate389(t, a)
	missing := a.request("GET", displayPath389+"?user=missing", "", "first-key", false)
	require.Equal(t, 404, missing.Code)
	for _, path := range []string{
		displayPath389 + "?user=default",
		displayPath389 + "?user=default&since=none",
		displayPath389,
		displayCoverPath389 + "?user=default",
	} {
		for _, key := range []string{"", "second-key", "invalid"} {
			for _, cookie := range []bool{false, true} {
				w := a.request("GET", path, "", key, cookie)
				require.Equal(t, 404, w.Code, "%s %q %v", path, key, cookie)
				require.Equal(t, missing.Body.String(), w.Body.String())
				require.Equal(t, missing.Header().Get("Content-Type"), w.Header().Get("Content-Type"))
			}
		}
	}
	for _, key := range []string{"first-key", "phone-key"} {
		require.Equal(t, "Song 389", state389(t, a, "user=default", key)["trackName"])
	}
}

// TestDisplayCover389 serves the current image as a 64x64 WebP and nothing else.
func TestDisplayCover389(t *testing.T) {
	a := newProfileTestApp(t)
	play389(t, a, "Song 389")
	var album int32
	require.NoError(t, a.store.QueryRow(
		"SELECT release_id FROM occurrences ORDER BY id DESC LIMIT 1").Scan(&album))
	id := uuid.New()
	var source bytes.Buffer
	require.NoError(t, png.Encode(&source, image.NewRGBA(image.Rect(0, 0, 128, 128))))
	require.NoError(t, imagecache.SaveImage(id, &source))
	t.Cleanup(func() { _ = imagecache.DeleteImage(id) })
	require.NoError(t, a.store.UpdateAlbum(context.Background(), db.UpdateAlbumOpts{ID: album, Image: id, ImageSrc: "upload"}))

	// A public profile reads state and cover without any key.
	public := state389(t, a, "user=default", "")
	open := a.request("GET", public["imageUrl"].(string), "", "", false)
	require.Equal(t, 200, open.Code, open.Body.String())
	require.Equal(t, "image/webp", open.Header().Get("Content-Type"))
	require.Equal(t, "RIFF", open.Body.String()[:4])

	// A repeated notification is ignored: same token and cover URL (ISSUE-393).
	play389(t, a, "Song 389")
	repeat := state389(t, a, "user=default", "")
	require.Equal(t, public["token"], repeat["token"])
	require.Equal(t, public["imageUrl"], repeat["imageUrl"])
	makePrivate389(t, a)

	link := state389(t, a, "user=default", "first-key")["imageUrl"].(string)
	require.Equal(t, displayCoverPath389+"?image="+id.String()+"&user=default", link)
	w := a.request("GET", link, "", "first-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "image/webp", w.Header().Get("Content-Type"))
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "RIFF", w.Body.String()[:4])
	require.Equal(t, 200, a.request("GET", displayCoverPath389+"?user=default", "", "first-key", false).Code)
	require.Equal(t, 404, a.request("GET", link, "", "", false).Code)
	require.Equal(t, 404, a.request("GET", displayCoverPath389+"?user=default&image="+uuid.NewString(), "", "first-key", false).Code)
}

// TestDisplayBudget389 keeps polling and ListenBrainz budgets independent for one address.
func TestDisplayBudget389(t *testing.T) {
	a := newProfileTestApp(t)
	const listenBrainz = "/apis/listenbrainz/1/user/default/playing-now"
	serve := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	// Loop past the limit so a window rollover during the test cannot hide the 429.
	exhaust := func(path string) {
		for range 100 {
			if serve(path).Code == 429 {
				return
			}
		}
		t.Fatalf("no 429 for %s", path)
	}
	exhaust(displayPath389 + "?user=default")
	require.Equal(t, 200, serve(listenBrainz).Code)
	a = newProfileTestApp(t)
	exhaust(listenBrainz)
	require.Equal(t, 200, serve(displayPath389+"?user=default").Code)
}
