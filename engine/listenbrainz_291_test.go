package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// ISSUE-291: Pano Scrobbler reads the whole profile through the ListenBrainz
// API. These tests replay the read journey of pano-scrobbler commit f87001c
// (main, 09/12/2026) and pin the response shapes the Kotlin DTOs deserialize:
// ListenBrainzDataClasses.kt requires every field asserted below to exist and
// be of the asserted type (extra fields are ignored by the client).
//
// The journey uses fictional music only; the MBID constants are test UUIDs.
// The playing-now submission and the imported listen use distinct MBIDs
// because catalog rows enforce uniqueness per recording/release/artist.
const (
	mbidRec291 = "61234567-89ab-cdef-0123-456789abcdef"
	mbidRel291 = "71234567-89ab-cdef-0123-456789abcdef"
	mbidArt291 = "81234567-89ab-cdef-0123-456789abcdef"
)

func requireMap(t *testing.T, raw any, name string) map[string]any {
	t.Helper()
	m, ok := raw.(map[string]any)
	require.Truef(t, ok, "%s must be a JSON object, got %T", name, raw)
	return m
}

// requireField pins a Kotlin non-nullable field: present and of the right JSON type.
func requireField(t *testing.T, obj map[string]any, key, typ string) any {
	t.Helper()
	raw, ok := obj[key]
	require.Truef(t, ok, "missing required field %q in %v", key, obj)
	switch typ {
	case "string":
		v, ok := raw.(string)
		require.Truef(t, ok, "%q must be a JSON string, got %T", key, raw)
		return v
	case "number":
		// The client decodes integers with TimeSerializer/Long/Int.
		require.Containsf(t, []string{"float64", "json.Number", "int64", "int"}, fmt.Sprintf("%T", raw), "%q must be a JSON number, got %T", key, raw)
		return raw
	case "array":
		v, ok := raw.([]any)
		require.Truef(t, ok, "%q must be a JSON array, got %T", key, raw)
		return v
	case "bool":
		v, ok := raw.(bool)
		require.Truef(t, ok, "%q must be a JSON bool, got %T", key, raw)
		return v
	}
	t.Fatalf("unknown requireField type %q", typ)
	return nil
}

func requireInt64(t *testing.T, obj map[string]any, key string) int64 {
	t.Helper()
	raw := requireField(t, obj, key, "number")
	switch v := raw.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	t.Fatalf("unreachable number type for %q", key)
	return 0
}

// TestIssue291PanoReadJourney replays login, recents, playing-now, count,
// charts and activity exactly as the Pano client issues them.
func TestIssue291PanoReadJourney(t *testing.T) {
	a := newProfileTestApp(t)

	// Login: lowercase token scheme, the response drives every later path.
	w := panoRequest191(a, "GET", "/apis/listenbrainz/1/validate-token", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var login map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &login))
	require.Equal(t, true, login["valid"])
	require.Equal(t, "default", login["user_name"])

	// Seed history through the client's own submission surface.
	atNew := time.Now().Add(-2 * time.Hour).Unix()
	atOld := time.Now().Add(-3 * time.Hour).Unix()
	w = panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", panoBody191("playing_now", []panoListen191{{
		artist: "Now Artist", track: "Now Track", album: "Now Album",
		durationMs: 245000, recording: mbidRec191, release: mbidRel191,
		artistMbid: mbidArt191, isrc: "BRAAA1910001",
	}}), "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	w = panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", panoBody191("import", []panoListen191{
		{artist: "Journey Artist", track: "Journey Track A", album: "Journey Album", at: atNew, durationMs: 200000, recording: mbidRec291, release: mbidRel291, artistMbid: mbidArt291},
		{artist: "Plain Artist", track: "Plain Track", album: "Plain Album", at: atOld, durationMs: 200000},
	}), "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	resolveFixtureHistory(t, a)
	// Fixtures disable MusicBrainz enrichment, so pin the declared MBIDs into
	// the catalog rows the ingestion created; the projection must then surface
	// them exactly as a resolved catalog would.
	// The imported occurrence keeps its title as a legacy track alias.
	const journey = `(SELECT alias FROM track_aliases WHERE track_id=o.legacy_track_id AND is_primary=1 LIMIT 1)='Journey Track A'`
	require.NoError(t, a.store.Exec(`UPDATE recordings SET musicbrainz_id=? WHERE id IN (SELECT o.recording_id FROM occurrences o WHERE `+journey+`)`, mbidRec291))
	require.NoError(t, a.store.Exec(`UPDATE releases SET musicbrainz_id=? WHERE id IN (SELECT o.release_id FROM occurrences o WHERE `+journey+`)`, mbidRel291))
	require.NoError(t, a.store.Exec(`UPDATE artists SET musicbrainz_id=? WHERE id IN (SELECT at.artist_id FROM artist_tracks at WHERE at.track_id IN (SELECT o.id FROM occurrences o WHERE `+journey+`))`, mbidArt291))

	// Recents page 1: user/{u}/listens?count=25, as getRecents sends it.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/user/default/listens?count=25", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var page map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	payload := requireMap(t, page["payload"], "payload")
	require.EqualValues(t, 2, requireInt64(t, payload, "count"))
	requireField(t, payload, "latest_listen_ts", "number")
	requireField(t, payload, "oldest_listen_ts", "number")
	listens := requireField(t, payload, "listens", "array").([]any)
	require.Len(t, listens, 2)
	first := requireMap(t, listens[0], "listens[0]")
	require.Equal(t, atNew, requireInt64(t, first, "listened_at"))
	requireField(t, first, "inserted_at", "number")
	msid, ok := requireField(t, first, "recording_msid", "string").(string)
	require.True(t, ok)
	_, err := uuid.Parse(msid)
	require.NoError(t, err, "recording_msid must be a UUID for the delete-listen body")
	meta := requireMap(t, first["track_metadata"], "track_metadata")
	require.Equal(t, "Journey Track A", requireField(t, meta, "track_name", "string"))
	require.Equal(t, "Journey Artist", requireField(t, meta, "artist_name", "string"))
	require.Equal(t, "Journey Album", requireField(t, meta, "release_name", "string"))
	// The Pano reads mbid_mapping first for MBIDs and album art.
	mapping := requireMap(t, meta["mbid_mapping"], "mbid_mapping")
	require.Equal(t, mbidRec291, requireField(t, mapping, "recording_mbid", "string"))
	require.Equal(t, mbidRel291, requireField(t, mapping, "release_mbid", "string"))
	require.Equal(t, []any{mbidArt291}, requireField(t, mapping, "artist_mbids", "array"))

	// Page 2: max_ts is the previous page's oldest timestamp, exclusive.
	oldestInPage := requireInt64(t, requireMap(t, listens[1], "listens[1]"), "listened_at")
	w = panoRequest191(a, "GET", fmt.Sprintf("/apis/listenbrainz/1/user/default/listens?max_ts=%d&count=25", oldestInPage), "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, requireMap(t, page["payload"], "payload")["listens"].([]any), 0)

	// Now playing: payload.listens[0] without listened_at, with playing_now.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/user/default/playing-now", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	np := requireMap(t, page["payload"], "payload")
	require.EqualValues(t, 1, requireInt64(t, np, "count"))
	require.Equal(t, true, requireField(t, np, "playing_now", "bool"))
	npListen := requireMap(t, requireField(t, np, "listens", "array").([]any)[0], "playing-now listen")
	_, hasListenedAt := npListen["listened_at"]
	require.False(t, hasListenedAt, "playing-now must not carry listened_at")
	require.Equal(t, true, requireField(t, npListen, "playing_now", "bool"))
	// The submitted track_metadata echoes verbatim, like upstream does.
	npMeta := requireMap(t, npListen["track_metadata"], "np track_metadata")
	require.Equal(t, "Now Track", requireField(t, npMeta, "track_name", "string"))
	require.Equal(t, "Now Artist", requireField(t, npMeta, "artist_name", "string"))
	require.Equal(t, "Now Album", requireField(t, npMeta, "release_name", "string"))
	npInfo := requireMap(t, npMeta["additional_info"], "np additional_info")
	require.EqualValues(t, 245000, requireInt64(t, npInfo, "duration_ms"))
	require.Equal(t, mbidRec191, requireField(t, npInfo, "recording_mbid", "string"))
	require.Equal(t, mbidRel191, requireField(t, npInfo, "release_mbid", "string"))
	require.Equal(t, []any{mbidArt191}, requireField(t, npInfo, "artist_mbids", "array"))
	require.Equal(t, "BRAAA1910001", requireField(t, npInfo, "isrc", "string"))
	require.Equal(t, "Pano Scrobbler", requireField(t, npInfo, "submission_client", "string"))
	require.Equal(t, "1.40", requireField(t, npInfo, "submission_client_version", "string"))
	// The client did not send artist_names; the resolved catalog completes it.
	require.Equal(t, []any{"Now Artist"}, requireField(t, npInfo, "artist_names", "array"))
	// No mbid_mapping was submitted, so the catalog supplies the recording MBID.
	npMapping := requireMap(t, npMeta["mbid_mapping"], "np mbid_mapping")
	require.Equal(t, mbidRec191, requireField(t, npMapping, "recording_mbid", "string"))

	// Drawer counter.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/user/default/listen-count", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.EqualValues(t, 2, requireInt64(t, requireMap(t, page["payload"], "payload"), "count"))

	// Charts: artists/releases/recordings require count, offset, range,
	// from_ts, to_ts and last_updated. Names are non-nullable in the Pano
	// DTOs; MBID keys are nullable lists/strings.
	for _, tc := range []struct {
		route, listKey, totalKey string
		requiredKeys             []string
		nullableKeys             []string
	}{
		{"artists", "artists", "total_artist_count", []string{"artist_name"}, []string{"artist_mbids"}},
		{"releases", "releases", "total_release_count", []string{"artist_name", "release_name"}, []string{"artist_mbids", "release_mbid"}},
		{"recordings", "recordings", "total_recording_count", []string{"artist_name", "track_name"}, []string{"artist_mbids", "recording_mbid", "release_name", "release_mbid"}},
	} {
		w = panoRequest191(a, "GET", "/apis/listenbrainz/1/stats/user/default/"+tc.route+"?range=all_time&count=25&offset=0", "", "first-key", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		sp := requireMap(t, page["payload"], "payload")
		requireField(t, sp, "count", "number")
		requireField(t, sp, "offset", "number")
		require.Equal(t, "all_time", requireField(t, sp, "range", "string"))
		requireField(t, sp, "from_ts", "number")
		requireField(t, sp, "to_ts", "number")
		requireField(t, sp, "last_updated", "number")
		requireField(t, sp, tc.totalKey, "number")
		items := requireField(t, sp, tc.listKey, "array").([]any)
		require.NotEmpty(t, items, tc.route)
		for _, raw := range items {
			item := requireMap(t, raw, tc.route+" item")
			for _, key := range tc.requiredKeys {
				requireField(t, item, key, "string")
			}
			requireField(t, item, "listen_count", "number")
			for _, key := range tc.nullableKeys {
				value, ok := item[key]
				if !ok || value == nil {
					continue
				}
				switch value.(type) {
				case string, []any:
				default:
					t.Fatalf("%s.%s must be a JSON string or array, got %T", tc.route, key, value)
				}
			}
		}
	}
	// The Pano reads artist_mbids (plural) on artist rows.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/stats/user/default/artists?range=all_time&count=25&offset=0", "", "first-key", "")
	var artistsResp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &artistsResp))
	payloadObj := requireMap(t, artistsResp["payload"], "payload")
	rawArtists, okArtists := payloadObj["artists"]
	require.True(t, okArtists, "artists key missing: %s", w.Body.String())
	artists := rawArtists.([]any)
	foundMbid := false
	for _, raw := range artists {
		item := requireMap(t, raw, "artist item")
		if item["artist_name"] == "Journey Artist" {
			foundMbid = true
			require.Equal(t, []any{mbidArt291}, item["artist_mbids"])
		}
	}
	require.True(t, foundMbid, "artist_mbids missing on the seeded artist row")
	// The seeded release and recording rows surface their MBIDs for album art
	// and tap-through in the Pano.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/stats/user/default/releases?range=all_time&count=25&offset=0", "", "first-key", "")
	var releasesResp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &releasesResp))
	rawReleases, okReleases := requireMap(t, releasesResp["payload"], "payload")["releases"]
	require.True(t, okReleases, "releases key missing: %s", w.Body.String())
	releases := rawReleases.([]any)
	for _, raw := range releases {
		item := requireMap(t, raw, "release item")
		if item["release_name"] == "Journey Album" {
			require.Equal(t, mbidRel291, item["release_mbid"])
			require.Equal(t, []any{mbidArt291}, item["artist_mbids"])
		}
	}
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/stats/user/default/recordings?range=all_time&count=25&offset=0", "", "first-key", "")
	var recordingsResp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &recordingsResp))
	rawRecordings, okRecordings := requireMap(t, recordingsResp["payload"], "payload")["recordings"]
	require.True(t, okRecordings, "recordings key missing: %s", w.Body.String())
	recordings := rawRecordings.([]any)
	for _, raw := range recordings {
		item := requireMap(t, raw, "recording item")
		if item["track_name"] == "Journey Track A" {
			require.Equal(t, mbidRec291, item["recording_mbid"])
			require.Equal(t, mbidRel291, item["release_mbid"])
			require.Equal(t, "Journey Album", item["release_name"])
		}
	}

	// Listening activity: no pagination, buckets carry from/to/name/count.
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/stats/user/default/listening-activity?range=all_time", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	ap := requireMap(t, page["payload"], "payload")
	requireField(t, ap, "from_ts", "number")
	requireField(t, ap, "to_ts", "number")
	requireField(t, ap, "last_updated", "number")
	activity := requireField(t, ap, "listening_activity", "array").([]any)
	require.NotEmpty(t, activity)
	sum := int64(0)
	for _, raw := range activity {
		item := requireMap(t, raw, "activity item")
		requireField(t, item, "from_ts", "number")
		requireField(t, item, "to_ts", "number")
		requireField(t, item, "time_range", "string")
		sum += requireInt64(t, item, "listen_count")
	}
	require.EqualValues(t, 2, sum)
}

// TestIssue291PanoNowPlayingEcho verifies the whole submitted track_metadata is
// echoed verbatim, including unknown additional_info and mbid_mapping keys,
// with catalog completion only for the fields the client omitted.
func TestIssue291PanoNowPlayingEcho(t *testing.T) {
	a := newProfileTestApp(t)
	body := `{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"Echo Artist","track_name":"Echo Track","custom_top":"keep-top","additional_info":{"custom_app_key":"keep-this","media_player":"EchoPlayer","duration_ms":210000},"mbid_mapping":{"custom_mapping":"mapped"}}}]}`
	w := panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", body, "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	a.settlePlayback(t)
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/user/default/playing-now", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var page map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	listens := requireMap(t, requireMap(t, page["payload"], "payload"), "payload")["listens"].([]any)
	meta := requireMap(t, requireMap(t, listens[0], "listen")["track_metadata"], "track_metadata")
	// Submitted identity and unknown keys echo untouched.
	require.Equal(t, "Echo Artist", meta["artist_name"])
	require.Equal(t, "Echo Track", meta["track_name"])
	require.Equal(t, "keep-top", meta["custom_top"])
	info := requireMap(t, meta["additional_info"], "additional_info")
	require.Equal(t, "keep-this", info["custom_app_key"])
	require.Equal(t, "EchoPlayer", info["media_player"])
	require.EqualValues(t, 210000, requireInt64(t, info, "duration_ms"))
	// Not submitted: artist_names and release_name come from the catalog
	// (the album was created from the track title because no release arrived).
	require.Equal(t, []any{"Echo Artist"}, info["artist_names"])
	require.Equal(t, "Echo Track", meta["release_name"])
	// The submitted mbid_mapping stays verbatim.
	mapping := requireMap(t, meta["mbid_mapping"], "mbid_mapping")
	require.Equal(t, "mapped", mapping["custom_mapping"])
	// A newer notification replaces the previous snapshot entirely.
	require.Equal(t, 200, panoRequest191(a, "POST", "/apis/listenbrainz/1/submit-listens", `{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"Next Artist","track_name":"Next Track"}}]}`, "first-key", "").Code)
	w = panoRequest191(a, "GET", "/apis/listenbrainz/1/user/default/playing-now", "", "first-key", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	next := requireMap(t, requireMap(t, requireMap(t, page["payload"], "payload")["listens"].([]any)[0], "listen")["track_metadata"], "next track_metadata")
	require.Equal(t, "Next Track", next["track_name"])
	require.NotContains(t, next, "custom_top")
	require.NotContains(t, requireMap(t, next["additional_info"], "next additional_info"), "custom_app_key")
}

// TestIssue291PanoUnsupportedScreens pins the 404 error envelope the Pano
// parses (ApiErrorDeserializer variant 3: {code, error}) for the screens that
// stay out of scope: following and metadata lookup. Favorites left this
// list when ISSUE-310 added the feedback routes, and deletion when ISSUE-353
// added delete-listen.
func TestIssue291PanoUnsupportedScreens(t *testing.T) {
	a := newProfileTestApp(t)
	for _, call := range []struct{ method, path string }{
		{"GET", "/apis/listenbrainz/1/user/default/following"},
		{"GET", "/apis/listenbrainz/1/metadata/lookup/"},
	} {
		w := panoRequest191(a, call.method, call.path, `{}`, "first-key", "")
		require.Equal(t, 404, w.Code, call.path)
		require.Contains(t, w.Body.String(), `"code":404`)
		require.Contains(t, w.Body.String(), `"error":`)
		require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"))
	}
}
