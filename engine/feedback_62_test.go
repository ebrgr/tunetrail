package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// TestBulkFeedbackParity compares the routed API with the original full-catalog
// resolution after each write, including collisions across distinct occurrences.
func TestBulkFeedbackParity(t *testing.T) {
	a := taskApp139(t)
	ctx := db.WithProfile(t.Context(), 2)
	const mbid = "23456789-abcd-4321-8abc-012345678901"
	const alternate = "23456789-abcd-4321-8abc-012345678902"
	const unknown = "12345678-abcd-4321-8abc-012345678900"
	const endpoint = "/apis/listenbrainz/1/feedback/user/"
	read := endpoint + "second/get-feedback-for-recordings"
	write := "/apis/listenbrainz/1/feedback/recording-feedback"
	for _, statement := range []string{
		`INSERT INTO tracks(id,release_id,duration) VALUES(14,11,60),(15,11,60)`,
		`INSERT INTO track_aliases VALUES(14,'Target Track','User',1),(15,'Target Track','User',1)`,
		`INSERT INTO artist_tracks VALUES(10,14,1),(10,15,1)`,
		`UPDATE occurrences SET disc_number=id WHERE id IN (13,14,15)`,
		`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,13,1700000000),(2,14,1700000000),(2,15,1700000000)`,
	} {
		require.NoError(t, a.store.Exec(statement))
	}
	for id, value := range map[int32]string{13: mbid, 14: alternate} {
		require.NoError(t, a.store.Exec(`UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=(SELECT recording_id FROM occurrences WHERE id=?)`, value, id))
	}

	full, err := feedbackview.FeedbackCatalog(ctx, a.store)
	require.NoError(t, err)
	require.Len(t, full, 4)
	msid := full[0].RecordingMSID
	require.EqualValues(t, 15, full[0].OccurrenceID)
	require.Equal(t, msid, full[1].RecordingMSID)
	require.Equal(t, msid, full[2].RecordingMSID)
	mixedMBIDs := []string{strings.ToUpper(mbid), unknown, mbid, alternate}
	mixedMSIDs := []string{msid, unknown, strings.ToUpper(msid), full[3].RecordingMSID}
	compare := func(t *testing.T, query, method, body string, mbids, msids []string, metadata bool) {
		t.Helper()
		got := a.request(method, read+query, body, "second-key", false)
		require.Equal(t, 200, got.Code, got.Body.String())
		require.JSONEq(t, legacyBulkFeedback62(t, ctx, a.store, mbids, msids, metadata), got.Body.String())
	}
	check := func(t *testing.T) {
		t.Helper()
		for _, metadata := range []bool{false, true} {
			meta := fmt.Sprintf("metadata=%t", metadata)
			query := "?" + meta + "&recording_mbids=" + strings.Join(mixedMBIDs, ",") + "&recording_msids=" + strings.Join(mixedMSIDs, ",")
			data := fmt.Sprintf(`{"recording_msids":%s,"recording_mbids":%s}`, json62(t, mixedMSIDs), json62(t, mixedMBIDs))
			compare(t, query, "GET", "", mixedMBIDs, mixedMSIDs, metadata)
			compare(t, "?"+meta, "POST", data, mixedMBIDs, mixedMSIDs, metadata)
			compare(t, "?"+meta+"&recording_mbids="+strings.Join(mixedMBIDs, ","), "GET", "", mixedMBIDs, nil, metadata)
			compare(t, "?"+meta+"&recording_msids="+strings.Join(mixedMSIDs, ","), "GET", "", nil, mixedMSIDs, metadata)
		}
	}
	check(t) // Empty preferences still produce requested metadata.
	for _, test := range []struct{ method, query, body, message string }{
		{"GET", "?recording_msids=" + msid + ",bad", "", "Invalid recording identifier"},
		{"GET", "?recording_mbids=00000000-0000-0000-0000-000000000000", "", "Invalid recording identifier"},
		{"GET", "?metadata=no", "", "Invalid metadata argument"},
		{"GET", "", "", "Provide between 1 and 1000 recording identifiers"},
		{"POST", "", `{"recording_msids":[7]}`, "Invalid JSON document submitted"},
		{"POST", "", `{"recording_mbids":["bad"]}`, "Invalid recording identifier"},
		{"POST", "", `{"recording_msids":["bad"]}`, "Invalid recording identifier"},
	} {
		got := a.request(test.method, read+test.query, test.body, "", false)
		require.Equal(t, 400, got.Code)
		require.JSONEq(t, fmt.Sprintf(`{"code":400,"error":%q}`, test.message), got.Body.String())
	}

	post := func(mbid string, score int) {
		t.Helper()
		got := a.request("POST", write, fmt.Sprintf(`{"recording_mbid":%q,"score":%d}`, mbid, score), "second-key", false)
		require.Equal(t, 200, got.Code)
	}
	post(mbid, 1)
	check(t) // The newer competing MBID has no saved score.
	post(alternate, -1)
	check(t)
	post(alternate, 0)
	check(t)
	require.NoError(t, a.store.Exec(`DELETE FROM listens WHERE profile_id=2 AND track_id=14`))
	check(t)
	require.NoError(t, a.store.MergeTracks(ctx, 15, 13))
	check(t)
	require.NoError(t, a.store.Exec(`UPDATE track_aliases SET alias='Renamed Track' WHERE track_id=13`))
	check(t)
	require.NoError(t, a.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,14,1700000001),(1,14,1700000001)`))
	check(t)
	require.NoError(t, a.store.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMSID: msid, Score: 1, Created: 1}, false))
	check(t)
	require.NoError(t, a.store.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMSID: msid, Score: -1, Created: 2_000_000_000}, false))
	check(t)
	post(mbid, 0)
	check(t)

	q := "?metadata=true&recording_msids=" + url.QueryEscape(msid)
	got := a.request("GET", endpoint+"default/get-feedback-for-recordings"+q, "", "first-key", false)
	require.Equal(t, 200, got.Code)
	require.Contains(t, got.Body.String(), `"score":0`)
	require.NotContains(t, got.Body.String(), mbid)
	private := true
	require.NoError(t, a.store.UpdateListeningProfile(ctx, 2, "Second", nil, &private))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		body := ""
		if method == http.MethodPost {
			body = fmt.Sprintf(`{"recording_msids":[%q]}`, msid)
		}
		unknownUser := a.request(method, endpoint+"missing/get-feedback-for-recordings"+q, body, "", false)
		require.Equal(t, 404, unknownUser.Code)
		require.JSONEq(t, `{"code":404,"error":"Cannot find user: missing"}`, unknownUser.Body.String())
		for _, key := range []string{"", "first-key", "invalid"} {
			got := a.request(method, read+q, body, key, false)
			require.Equal(t, 404, got.Code)
			require.JSONEq(t, `{"code":404,"error":"Cannot find user: second"}`, got.Body.String())
		}
	}
	check(t)
}

// TestBulkFeedbackEventDurations checks that separate versions of an occurrence
// keep their own reported durations and derived identifiers.
func TestBulkFeedbackEventDurations(t *testing.T) {
	a := newProfileTestApp(t)
	for i, duration := range []int{60123, 61123, 61456} {
		body := fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{"artist_name":"Fictional Artist","track_name":"Fictional Song","additional_info":{"duration_ms":%d}}}]}`, 1700000000+60*i, duration)
		got := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "second-key", false)
		require.Equal(t, 200, got.Code, got.Body.String())
	}
	resolveFixtureHistory(t, a)
	ctx := db.WithProfile(t.Context(), 2)
	full, err := feedbackview.FeedbackCatalog(ctx, a.store)
	require.NoError(t, err)
	require.Len(t, full, 3)
	require.Equal(t, full[0].OccurrenceID, full[2].OccurrenceID)
	require.Equal(t, full[0].RecordingMSID, full[1].RecordingMSID)
	require.NotEqual(t, full[0].RecordingMSID, full[2].RecordingMSID)
	ids := []string{full[0].RecordingMSID, full[2].RecordingMSID}
	got := a.request(http.MethodGet, "/apis/listenbrainz/1/feedback/user/second/get-feedback-for-recordings?metadata=true&recording_msids="+strings.Join(ids, ","), "", "", false)
	require.Equal(t, 200, got.Code, got.Body.String())
	require.JSONEq(t, legacyBulkFeedback62(t, ctx, a.store, nil, ids, true), got.Body.String())
	require.Contains(t, got.Body.String(), `"duration_ms":61456`)
	require.Contains(t, got.Body.String(), `"duration_ms":60123`)
}

// legacyBulkFeedback62 applies the original first-catalog-row and first-saved-row rules.
func legacyBulkFeedback62(t *testing.T, ctx context.Context, store db.FeedbackStore, mbids, msids []string, metadata bool) string {
	t.Helper()
	full, err := feedbackview.FeedbackCatalog(ctx, store)
	require.NoError(t, err)
	saved, err := store.RecordingFeedback(ctx)
	require.NoError(t, err)
	items := []map[string]any{}
	for kind, ids := range [][]string{mbids, msids} {
		for _, raw := range ids {
			id := strings.ToLower(raw)
			fields := []string{"recording_mbid", "recording_msid"}
			item := map[string]any{"recording_mbid": nil, "recording_msid": nil, "created": nil, "score": 0, "user_id": "second"}
			item[fields[kind]] = id
			resolved := ""
			for _, track := range full {
				if kind == 0 && track.RecordingMBID == id || kind == 1 && track.RecordingMSID == id {
					if metadata && item["track_metadata"] == nil {
						item["track_metadata"] = track.Metadata
					}
					if kind == 1 && track.RecordingMBID != "" {
						resolved = track.RecordingMBID
						break
					}
				}
			}
			for _, f := range saved {
				if kind == 0 && f.RecordingMBID == id || kind == 1 && (f.RecordingMSID == id || resolved != "" && f.RecordingMBID == resolved) {
					item["score"], item["created"] = f.Score, f.Created
					break
				}
			}
			items = append(items, item)
		}
	}
	return json62(t, map[string]any{"feedback": items})
}

// json62 encodes fixtures and the reference response without ignoring marshal errors.
func json62(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	require.NoError(t, err)
	return string(b)
}

type feedbackWithoutHistory62 struct{ db.RecordingFeedbackReader }

// FeedbackCatalog detects the legacy full-history lookup on the bulk route.
func (s feedbackWithoutHistory62) FeedbackCatalog(context.Context) ([]db.FeedbackTrack, error) {
	return nil, errors.New("unexpected full feedback catalog read")
}

// FeedbackRecordingTracks detects even a targeted history read on the fast paths.
func (s feedbackWithoutHistory62) FeedbackRecordingTracks(context.Context, []string, []string, bool, func(map[string]any) (string, error)) ([]db.FeedbackTrack, error) {
	return nil, errors.New("unexpected targeted feedback catalog read")
}

// TestBulkFeedbackSkipsHistory runs the fast paths through the production middleware and handler.
func TestBulkFeedbackSkipsHistory(t *testing.T) {
	a := taskApp139(t)
	router := chi.NewRouter()
	router.With(middleware.ListenBrainzStats(a.store)).Get(
		"/apis/listenbrainz/1/feedback/user/{user}/get-feedback-for-recordings",
		handlers.LbzFeedbackHandler(feedbackWithoutHistory62{a.store}, true))
	a.router = router

	const id = "23456789-abcd-4321-8abc-012345678901"
	const read = "/apis/listenbrainz/1/feedback/user/second/get-feedback-for-recordings"
	got := a.request(http.MethodGet, read+"?recording_msids="+id, "", "", false)
	require.Equal(t, 200, got.Code, got.Body.String())
	require.Contains(t, got.Body.String(), `"score":0`)
	ctx := db.WithProfile(t.Context(), 2)
	require.NoError(t, a.store.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMSID: id, Score: -1, Created: 1}, false))
	got = a.request(http.MethodGet, read+"?recording_msids="+id, "", "", false)
	require.Equal(t, 200, got.Code, got.Body.String())
	require.Contains(t, got.Body.String(), `"score":-1`)
	require.NoError(t, a.store.SetRecordingFeedback(ctx, db.RecordingFeedback{RecordingMBID: id, Score: 1, Created: 1}, false))
	got = a.request(http.MethodGet, read+"?recording_mbids="+id, "", "", false)
	require.Equal(t, 200, got.Code, got.Body.String())
	require.Contains(t, got.Body.String(), `"score":1`)
}
