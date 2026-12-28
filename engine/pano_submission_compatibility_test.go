package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// ISSUE-191: Pano Scrobbler configures the server root without the final "1/"
// (the login screen appends the trailing slash and the adapter adds "1/").
// These tests replay the exact request shapes the client produces
// (pano-scrobbler commit 4b5c631) against the production router, so the
// server-side contract is verified without an Android device.

// Valid test identifiers only; no real MusicBrainz data is involved.
const (
	mbidRec191 = "01234567-89ab-cdef-0123-456789abcdef"
	mbidRel191 = "11234567-89ab-cdef-1123-456789abcdef"
	mbidRg191  = "21234567-89ab-cdef-2123-456789abcdef"
	mbidArt191 = "31234567-89ab-cdef-3123-456789abcdef"
	mbidTrk191 = "41234567-89ab-cdef-4123-456789abcdef"
)

// panoListen191 is one payload item with the fields the Pano adapter emits.
type panoListen191 struct {
	artist       string
	track        string
	album        string
	at           int64 // zero omits listened_at, as Pano does for playing_now
	durationMs   int64
	recording    string
	release      string
	releaseGroup string
	artistMbid   string
	trackMbid    string
	isrc         string
	player       string
}

// panoBody191 serializes a Pano-shaped submit-listens body. Pano sends
// additional_info with duration_ms, MBIDs, ISRC, media_player and submission
// client fields; all of them must pass admission without breaking the contract.
func panoBody191(kind string, entries []panoListen191) string {
	items := make([]string, len(entries))
	for i, e := range entries {
		timestamp := ""
		if e.at != 0 {
			timestamp = fmt.Sprintf(`"listened_at":%d,`, e.at)
		}
		info := []string{fmt.Sprintf(`"duration_ms":%d`, e.durationMs)}
		if e.recording != "" {
			info = append(info, fmt.Sprintf(`"recording_mbid":%q`, e.recording))
		}
		if e.release != "" {
			info = append(info, fmt.Sprintf(`"release_mbid":%q`, e.release))
		}
		if e.releaseGroup != "" {
			info = append(info, fmt.Sprintf(`"release_group_mbid":%q`, e.releaseGroup))
		}
		if e.artistMbid != "" {
			info = append(info, fmt.Sprintf(`"artist_mbids":[%q]`, e.artistMbid))
		}
		if e.trackMbid != "" {
			info = append(info, fmt.Sprintf(`"track_mbid":%q`, e.trackMbid))
		}
		if e.isrc != "" {
			info = append(info, fmt.Sprintf(`"isrc":%q`, e.isrc))
		}
		if e.player != "" {
			info = append(info, fmt.Sprintf(`"media_player":%q`, e.player))
		}
		info = append(info, `"submission_client":"Pano Scrobbler"`, `"submission_client_version":"1.40"`)
		album := ""
		if e.album != "" {
			album = fmt.Sprintf(`"release_name":%q,`, e.album)
		}
		items[i] = fmt.Sprintf(`{%s"track_metadata":{%s"artist_name":%q,"track_name":%q,"additional_info":{%s}}}`,
			timestamp, album, e.artist, e.track, strings.Join(info, ","))
	}
	return fmt.Sprintf(`{"listen_type":%q,"payload":[%s]}`, kind, strings.Join(items, ","))
}

// panoRequest191 mirrors the Pano client: lowercase token scheme, JSON body,
// optional idempotency key and query string (return_msid).
func panoRequest191(a *profileTestApp, method, path, body, key, idempotency string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://koito.test"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Authorization", "token "+key)
	}
	if idempotency != "" {
		r.Header.Set("Idempotency-Key", idempotency)
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

// TestPanoLoginValidRevoked covers the login contract Pano depends on:
// a valid key validates with the owning profile slug, a revoked key keeps the
// 200/valid:false shape and immediately stops both reading and submission.
func TestPanoLoginValidRevoked(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	p1, err := a.store.GetListeningProfileByID(ctx, 1)
	require.NoError(t, err)
	p2, err := a.store.GetListeningProfileByID(ctx, 2)
	require.NoError(t, err)

	for _, tc := range []struct{ key, slug string }{{"first-key", p1.Slug}, {"second-key", p2.Slug}} {
		w := panoRequest191(a, "GET", "/apis/listenbrainz/1/validate-token", "", tc.key, "")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.JSONEq(t, fmt.Sprintf(`{"code":200,"message":"Token valid.","valid":true,"user_name":%q}`, tc.slug), w.Body.String())
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
	// Revocation deletes the key row: validation reports valid:false and Pano
	// rejects the login because user_name is absent.
	require.NoError(t, a.store.Exec(`DELETE FROM api_keys WHERE key=?`, "second-key"))
	w := panoRequest191(a, "GET", "/apis/listenbrainz/1/validate-token", "", "second-key", "")
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"code":200,"message":"Token invalid.","valid":false}`, w.Body.String())
	require.NotContains(t, w.Body.String(), "user_name")
	w = panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "After revoke", 1730000000), "second-key", "")
	require.Equal(t, 401, w.Code, w.Body.String())
	// Revoking one key leaves other profile keys working.
	require.Equal(t, 200, panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "First survives", 1730000000), "first-key", "").Code)
}

// TestPanoPlayingNowReturnMsid replays the playing_now request with the
// return_msid=true query parameter. The server acknowledges with the historical
// body without recording_msid: Pano's nullable DTO tolerates the absence, but
// the "now playing" state reaching TuneTrail must be confirmed on a device.
func TestPanoPlayingNowReturnMsid(t *testing.T) {
	a := newProfileTestApp(t)
	body := panoBody191("playing_now", []panoListen191{{
		artist: "Pano Artist", track: "Pano Track", album: "Pano Album",
		durationMs: 245000, recording: mbidRec191, release: mbidRel191,
		releaseGroup: mbidRg191, artistMbid: mbidArt191, trackMbid: mbidTrk191,
		isrc: "BRAAA1910001", player: "Spotify",
	}})
	w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", body, "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var result map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Equal(t, "ok", result["status"])
	msid, err := uuid.Parse(result["recording_msid"])
	require.NoError(t, err)
	require.Equal(t, uuid.Version(5), msid.Version())
	repeated := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", body, "first-key", "")
	require.JSONEq(t, w.Body.String(), repeated.Body.String())
	np := getJSON(t, a, "/apis/listenbrainz/1/user/default/playing-now")["payload"].(map[string]any)
	require.EqualValues(t, 1, np["count"])
	require.Equal(t, "Pano Track", np["listens"].([]any)[0].(map[string]any)["track_metadata"].(map[string]any)["track_name"])
	// playing_now never admits history or receipts.
	for _, table := range []string{"listens", "ingest_events"} {
		n, err := a.store.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		require.Zero(t, n, table)
	}
	require.Equal(t, 401, panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", body, "missing-key", "").Code)
}

// TestPanoSingleOriginalTime checks that a single listen keeps its
// original timestamp and records the declared submission client.
func TestPanoSingleOriginalTime(t *testing.T) {
	a := newProfileTestApp(t)
	const at = int64(1730000000)
	body := panoBody191("single", []panoListen191{{
		artist: "Single Artist", track: "Single Track", album: "Single Album",
		at: at, durationMs: 245000, recording: mbidRec191,
		release: mbidRel191, releaseGroup: mbidRg191, artistMbid: mbidArt191,
	}})
	w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", body, "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	var saved int64
	var client string
	require.NoError(t, a.store.QueryRow("SELECT listened_at, client FROM listens WHERE profile_id=1").Scan(&saved, &client))
	require.Equal(t, at, saved)
	require.Equal(t, "Pano Scrobbler", client)
}

// TestPanoImportBatchOriginalTime checks the offline queue path: one
// import request with several items keeps each original timestamp and order.
func TestPanoImportBatchOriginalTime(t *testing.T) {
	a := newProfileTestApp(t)
	entries := []panoListen191{
		{artist: "Batch Artist", track: "Batch 1", album: "Batch Album", at: 1730000000, durationMs: 200000},
		{artist: "Batch Artist", track: "Batch 2", album: "Batch Album", at: 1730000300, durationMs: 200000},
		{artist: "Batch Artist", track: "Batch 3", album: "Batch Album", at: 1730000600, durationMs: 200000},
	}
	w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", panoBody191("import", entries), "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	for _, want := range []int64{1730000000, 1730000300, 1730000600} {
		n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1 AND listened_at=?", want)
		require.NoError(t, err)
		require.Equal(t, 1, n, "listened_at=%d", want)
	}
	n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1")
	require.NoError(t, err)
	require.Equal(t, 3, n)
}

// TestPanoResendNoDuplicates replays the same single listen, the exact
// scenario of Pano's pending queue after a lost response. History never gains
// a duplicate: with duplicate review disabled the resent receipt is decided as
// a duplicate, and with review enabled it waits in the review queue.
func TestPanoResendNoDuplicates(t *testing.T) {
	body := panoBody191("single", []panoListen191{{
		artist: "Replay Artist", track: "Replay Track", album: "Replay Album",
		at: 1730001000, durationMs: 180000,
	}})

	t.Run("review disabled", func(t *testing.T) {
		a := newProfileTestApp(t)
		require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET ingest_review=0 WHERE id=1`))
		for range 2 {
			w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", body, "first-key", "")
			require.Equal(t, 200, w.Code, w.Body.String())
		}
		resolveFixtureHistory(t, a)
		n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1")
		require.NoError(t, err)
		require.Equal(t, 1, n)
		n, err = a.store.Count("SELECT count(*) FROM ingest_events WHERE state='duplicate'")
		require.NoError(t, err)
		require.Equal(t, 1, n)
		// A distinct timestamp is a distinct scrobble, not an over-broad match.
		w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", panoBody191("single", []panoListen191{{
			artist: "Replay Artist", track: "Replay Track", album: "Replay Album",
			at: 1730001060, durationMs: 180000,
		}}), "first-key", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		resolveFixtureHistory(t, a)
		n, err = a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1")
		require.NoError(t, err)
		require.Equal(t, 2, n)
	})

	t.Run("review enabled default", func(t *testing.T) {
		a := newProfileTestApp(t)
		for range 2 {
			w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", body, "first-key", "")
			require.Equal(t, 200, w.Code, w.Body.String())
		}
		resolveFixtureHistory(t, a)
		n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1")
		require.NoError(t, err)
		require.Equal(t, 1, n)
		n, err = a.store.Count("SELECT count(*) FROM ingest_events WHERE state='pending_duplicate'")
		require.NoError(t, err)
		require.Equal(t, 1, n)
	})
}

// TestPanoIdempotencyReplay checks the stronger retry path: the same
// body with the same Idempotency-Key replays the original receipt instead of
// admitting the listen again.
func TestPanoIdempotencyReplay(t *testing.T) {
	a := newProfileTestApp(t)
	body := panoBody191("single", []panoListen191{{
		artist: "Idem Artist", track: "Idem Track", album: "", at: 1730001200, durationMs: 180000,
	}})
	for range 2 {
		w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", body, "first-key", "pano-191-replay")
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	resolveFixtureHistory(t, a)
	n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=1")
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = a.store.Count("SELECT count(*) FROM ingest_events WHERE profile_id=1")
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

// TestPanoProfileIsolation checks that two device keys submit the same
// music into independent histories.
func TestPanoProfileIsolation(t *testing.T) {
	a := newProfileTestApp(t)
	const at = int64(1730001300)
	body := panoBody191("single", []panoListen191{{
		artist: "Shared Artist", track: "Shared Track", album: "", at: at, durationMs: 180000,
	}})
	for _, key := range []string{"first-key", "second-key"} {
		w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", body, key, "")
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	resolveFixtureHistory(t, a)
	for _, id := range []int{1, 2} {
		n, err := a.store.Count("SELECT count(*) FROM listens WHERE profile_id=? AND listened_at=?", id, at)
		require.NoError(t, err)
		require.Equal(t, 1, n, "profile %d", id)
	}
}

// TestUnsupportedPanoSurfaces404 documents the surfaces Pano calls
// outside the TuneTrail contract; every one is a plain 404 with no side effect.
func TestUnsupportedPanoSurfaces404(t *testing.T) {
	// History is supported since ISSUE-338 and deletion since ISSUE-353; the
	// remaining Pano surfaces stay unavailable.
	a := newProfileTestApp(t)
	for _, path := range []string{
		"feedback/import",
		"user/second/following", "metadata/lookup",
	} {
		for _, method := range []string{"GET", "POST"} {
			require.Equal(t, 404, a.request(method, "/apis/listenbrainz/1/"+path, `{}`, "second-key", false).Code, path)
		}
	}
}
