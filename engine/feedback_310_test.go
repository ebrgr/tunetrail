package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"

	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/stretchr/testify/require"
)

// TestFeedback310 exercises portable MSID resolution, privacy, metadata and web love/unlove.
func TestFeedback310(t *testing.T) {
	a := taskApp139(t)
	require.NoError(t, a.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,13,1700000000)`))
	path := "/apis/listenbrainz/1/feedback/recording-feedback"
	read := "/apis/listenbrainz/1/feedback/user/second/get-feedback"
	ctx := db.WithProfile(t.Context(), 2)
	catalog, err := feedbackview.FeedbackCatalog(ctx, a.store)
	require.NoError(t, err)
	require.NotEmpty(t, catalog)
	track := catalog[0]
	for _, body := range []string{`{}`, `{"recording_mbid":"bad","score":1}`, `{"recording_msid":"` + track.RecordingMSID + `","score":2}`, `{"recording_msid":"` + track.RecordingMSID + `","score":1,"extra":true}`, `{"recording_msid":"` + track.RecordingMSID + `","score":1} {}`} {
		w := a.request("POST", path, body, "second-key", false)
		require.Equal(t, 400, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"code":400`)
	}
	body := fmt.Sprintf(`{"recording_msid":%q,"score":1}`, track.RecordingMSID)
	require.Equal(t, 401, a.request("POST", path, body, "", true).Code)
	w := a.request("POST", path, body, "second-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	values, err := a.store.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Len(t, values, 1)
	if track.RecordingMBID != "" {
		require.Equal(t, track.RecordingMBID, values[0].RecordingMBID)
		require.Empty(t, values[0].RecordingMSID)
	} else {
		require.Equal(t, track.RecordingMSID, values[0].RecordingMSID)
	}
	w = a.request("GET", read+"?metadata=true", "", "second-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"track_metadata"`)
	var response struct {
		Feedback []map[string]any `json:"feedback"`
		Total    int              `json:"total_count"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, 1, response.Total)
	query := "/apis/listenbrainz/1/feedback/user/second/get-feedback-for-recordings?recording_msids=" + track.RecordingMSID
	w = a.request("GET", query, "", "second-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"score":1`)
	private := true
	p, err := a.store.GetListeningProfileByID(t.Context(), 2)
	require.NoError(t, err)
	require.NoError(t, a.store.UpdateListeningProfile(t.Context(), p.ID, p.DisplayName, nil, &private))
	for _, key := range []string{"", "first-key", "invalid"} {
		require.Equal(t, 404, a.request("GET", read, "", key, true).Code)
	}
	require.Equal(t, 200, a.request("GET", read, "", "second-key", false).Code)
	private = false
	require.NoError(t, a.store.UpdateListeningProfile(t.Context(), p.ID, p.DisplayName, nil, &private))
	unknown := "00000000-0000-4000-8000-000000000099"
	require.Equal(t, 200, a.request("POST", path, fmt.Sprintf(`{"recording_mbid":%q,"score":1}`, unknown), "second-key", false).Code)
	w = a.request("GET", "/second/favorites", "", "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), unknown)
	require.Contains(t, w.Body.String(), "Not listened to yet")
	w = a.request("GET", fmt.Sprintf("/second/track/%d", track.OccurrenceID), "", "", true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Remove favorite")
	form := url.Values{"score": {"0"}}
	w = taskRequest139(a, "POST", fmt.Sprintf("/second/favorite/%d", track.OccurrenceID), a.cookie, form, nil)
	require.Equal(t, 303, w.Code, w.Body.String())
	w = a.request("GET", query, "", "second-key", false)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"score":0`)
	require.Contains(t, w.Body.String(), `"created":null`)
}

// TestFeedbackArchive310 keeps orphan preferences portable and validates before writing listens.
func TestFeedbackArchive310(t *testing.T) {
	source := sourceApp103(t)
	ctx := db.WithProfile(t.Context(), 1)
	favorite := db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000099", Score: 1, Created: 100}
	rejected := db.RecordingFeedback{RecordingMSID: "00000000-0000-5000-8000-000000000098", Score: -1, Created: 200}
	require.NoError(t, source.store.SetRecordingFeedback(ctx, favorite, false))
	require.NoError(t, source.store.SetRecordingFeedback(ctx, rejected, false))
	data, doc := export103(t, source, "")
	require.Equal(t, "4", doc.Version)
	require.Len(t, doc.Favorites, 2)
	target := newProfileTestApp(t)
	import103(t, target, data, 303)
	values, err := target.store.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Equal(t, doc.Favorites, values)
	favorite.Created = 300
	favorite.Score = -1
	require.NoError(t, target.store.SetRecordingFeedback(ctx, favorite, false))
	import103(t, target, data, 303)
	values, err = target.store.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Equal(t, favorite, values[0])
	for _, version := range []string{"1", "2", "3"} {
		_, old := export103(t, source, "?version="+version)
		require.Empty(t, old.Favorites)
		data, err := json.Marshal(old)
		require.NoError(t, err)
		import103(t, target, data, 303)
	}
	values, err = target.store.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Equal(t, favorite, values[0])
	doc.Favorites[0].Score = 2
	bad, err := json.Marshal(doc)
	require.NoError(t, err)
	empty := newProfileTestApp(t)
	import103(t, empty, bad, 400)
	require.Zero(t, count103(t, empty, `SELECT count(*) FROM listens WHERE profile_id=1`))
	values, err = empty.store.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Empty(t, values)
	// Future optional fields are accepted without changing the version.
	future := strings.Replace(string(data), `"favorites":`, `"future_optional":{"value":true},"favorites":`, 1)
	import103(t, target, []byte(future), 303)
}

// TestFeedbackMSID310 promotes only identifiers heard by the token profile, never another profile.
func TestFeedbackMSID310(t *testing.T) {
	a := taskApp139(t)
	require.NoError(t, a.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,13,1700000000)`))
	mbid := "00000000-0000-4000-8000-000000000011"
	require.NoError(t, a.store.Exec(`UPDATE recordings SET musicbrainz_id=?,mbid_source='validated' WHERE id=(SELECT recording_id FROM occurrences WHERE id=13)`, mbid))
	catalog, err := feedbackview.FeedbackCatalog(db.WithProfile(t.Context(), 2), a.store)
	require.NoError(t, err)
	var msid string
	for _, track := range catalog {
		if track.OccurrenceID == 13 {
			msid = track.RecordingMSID
		}
	}
	require.NotEmpty(t, msid)
	body := fmt.Sprintf(`{"recording_msid":%q,"score":1}`, msid)
	path := "/apis/listenbrainz/1/feedback/recording-feedback"
	require.Equal(t, 200, a.request("POST", path, body, "second-key", false).Code)
	require.Equal(t, 200, a.request("POST", path, body, "first-key", false).Code)
	own, err := a.store.RecordingFeedback(db.WithProfile(t.Context(), 2))
	require.NoError(t, err)
	require.Equal(t, mbid, own[0].RecordingMBID)
	require.Empty(t, own[0].RecordingMSID)
	other, err := a.store.RecordingFeedback(db.WithProfile(t.Context(), 1))
	require.NoError(t, err)
	require.Equal(t, msid, other[0].RecordingMSID)
	require.Empty(t, other[0].RecordingMBID)
	w := a.request("GET", "/apis/listenbrainz/1/feedback/user/default/get-feedback?metadata=true", "", "first-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "Target Track")
	require.NotContains(t, w.Body.String(), `"track_metadata"`)
	// Removing the last listen preserves both preferences.
	require.NoError(t, a.store.Exec(`DELETE FROM listens WHERE profile_id=2 AND track_id=13`))
	own, err = a.store.RecordingFeedback(db.WithProfile(t.Context(), 2))
	require.NoError(t, err)
	require.Len(t, own, 1)
	w = a.request("POST", "/second/favorite/12", `{"score":1}`, "second-key", false)
	require.Equal(t, 404, w.Code)
	w = taskRequest139(a, "POST", "/second/favorite/12", a.cookie, url.Values{"score": {"1"}}, map[string]string{"Origin": "https://evil.example"})
	require.Equal(t, 403, w.Code)
}

// TestFeedbackPagination310 verifies rejection, removal, stable ordering and both bulk transports.
func TestFeedbackPagination310(t *testing.T) {
	a := newProfileTestApp(t)
	write := "/apis/listenbrainz/1/feedback/recording-feedback"
	read := "/apis/listenbrainz/1/feedback/user/default/get-feedback"
	ids := []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"}
	for i, id := range ids {
		score := 1
		if i == 1 {
			score = -1
		}
		w := a.request("POST", write, fmt.Sprintf(`{"recording_mbid":%q,"score":%d}`, id, score), "first-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NoError(t, a.store.SetRecordingFeedback(db.WithProfile(t.Context(), 1), db.RecordingFeedback{RecordingMBID: id, Score: score, Created: 100 + int64(i)}, false))
	}
	w := a.request("GET", read+"?count=1&offset=1", "", "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), ids[1])
	require.Contains(t, w.Body.String(), `"total_count":3`)
	require.Contains(t, w.Body.String(), `"count":1`)
	w = a.request("GET", read+"?score=-1", "", "", false)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), ids[1])
	require.NotContains(t, w.Body.String(), ids[0])
	for _, query := range []string{"count=-1", "offset=-1", "count=", "offset=", "score=", "score=2", "metadata=invalid"} {
		require.Equal(t, 400, a.request("GET", read+"?"+query, "", "", false).Code)
	}
	for _, query := range []string{"count=0", "offset=9223372036854775807", "offset=999999999999999999999999"} {
		w = a.request("GET", read+"?"+query, "", "", false)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `"feedback":[]`)
	}
	bulk := "/apis/listenbrainz/1/feedback/user/default/get-feedback-for-recordings"
	w = a.request("POST", bulk, fmt.Sprintf(`{"recording_mbids":[%q]}`, ids[1]), "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"score":-1`)
	w = a.request("GET", bulk+"?recording_msids="+ids[1], "", "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"score":0`)
	require.Contains(t, w.Body.String(), `"created":null`)
	w = a.request("POST", write, fmt.Sprintf(`{"recording_mbid":%q,"score":0}`, ids[1]), "first-key", false)
	require.Equal(t, 200, w.Code)
	w = a.request("GET", read+"?score=-1", "", "", false)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"feedback":[]`)
}

// TestArchiveV3Compatibility310 restores pre-feedback JSON and package histories with metadata.
func TestArchiveV3Compatibility310(t *testing.T) {
	source := sourceApp103(t)
	data, doc := export103(t, source, "?version=3")
	require.Equal(t, "3", doc.Version)
	require.NotEmpty(t, doc.Listens[0].Track.Metadata)
	for _, packaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("package=%t", packaged), func(t *testing.T) {
			target := newProfileTestApp(t)
			if packaged {
				digest := sha256.Sum256(data)
				manifest := export.PackageManifest{Format: export.PackageFormat, Version: export.PackageVersion, History: export.PackageFile{File: export.PackageHistoryFile, Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}, Images: []export.PackageImage{}}
				raw, err := json.Marshal(manifest)
				require.NoError(t, err)
				folder103(t, target, zip103(t, map[string][]byte{export.PackageHistoryFile: data, export.PackageManifestFile: raw}), 204)
			} else {
				import103(t, target, data, 303)
			}
			_, restored := export103(t, target, "")
			require.Len(t, restored.Listens, 1)
			require.Equal(t, doc.Listens[0].Track.Metadata, restored.Listens[0].Track.Metadata)
			require.Equal(t, doc.Listens[0].ListenedAt, restored.Listens[0].ListenedAt)
			require.Empty(t, restored.Favorites)
		})
	}
}
