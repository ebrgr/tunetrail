package engine

import (
	"context"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/stretchr/testify/require"
)

// TestRecordingIdentityAdmin243 drives the ISSUE-243 tools over HTTP: separating a standalone track
// from a shared recording with a reviewed plan, correcting its recording MBID, and the merge offered
// when the corrected MBID belongs to another recording. Catalog management is required throughout.
func TestRecordingIdentityAdmin243(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	const shared, owner = "fa000000-0000-4000-8000-000000000001", "fa000000-0000-4000-8000-0000000000bb"
	for _, q := range []string{
		`INSERT INTO recordings(id,musicbrainz_id) VALUES(50,'` + shared + `'),(51,'` + owner + `')`,
		`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(60,50,'Song A'),(61,50,'Song B'),(62,51,'Owner')`,
		`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,60,100),(2,61,101),(3,61,102),(2,62,103)`,
		// A second account manages only its own profile.
		`UPDATE users SET status='active',role='user',password=X'01' WHERE id=2`,
	} {
		require.NoError(t, a.store.Exec(q))
	}
	member, err := a.store.SaveSession(ctx, 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	h, err := adminui.New(a.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), TempDir: t.TempDir()})
	require.NoError(t, err)
	call := func(method, path string, values url.Values, cookie string) *httptest.ResponseRecorder {
		body := ""
		if values != nil {
			body = values.Encode()
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	extract := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
		require.Len(t, m, 2, w.Body.String())
		return m[1]
	}
	form := func(w *httptest.ResponseRecorder, extra url.Values) url.Values {
		v := url.Values{"csrf_token": {extract(w, "csrf_token")}, "profile_id": {"2"}, "profile_slug": {"second"}}
		if m := regexp.MustCompile(`name="submission_token" value="([^"]+)"`).FindStringSubmatch(w.Body.String()); len(m) == 2 {
			v.Set("submission_token", m[1])
		}
		maps.Copy(v, extra)
		return v
	}
	recordingOf := func(occurrence int) (id int64, mbid string) {
		t.Helper()
		var nullable *string
		require.NoError(t, a.store.QueryRow(`SELECT r.id,r.musicbrainz_id FROM occurrences o JOIN recordings r ON r.id=o.recording_id
			WHERE o.id=?`, occurrence).Scan(&id, &nullable))
		if nullable != nil {
			mbid = *nullable
		}
		return id, mbid
	}

	// The standalone editor shows the shared recording and offers only the reviewed separation.
	edit := call("GET", "/second/manage/track/61/edit", nil, a.cookie)
	require.Equal(t, 200, edit.Code, edit.Body.String())
	require.Contains(t, edit.Body.String(), "This recording is shared with 1 other tracks")
	require.Contains(t, edit.Body.String(), `/second/manage/track/61/review?action=split`)
	require.NotContains(t, edit.Body.String(), "/recording-mbid")

	// Members cannot review or apply catalog changes.
	denied := call("GET", "/second/manage/track/61/review?action=split", nil, member.ID.String())
	require.Equal(t, 403, denied.Code, denied.Body.String())
	require.Equal(t, 403, call("POST", "/second/manage/track/61/recording-mbid", url.Values{"mbid": {""}}, member.ID.String()).Code)

	review := call("GET", "/second/manage/track/61/review?action=split", nil, a.cookie)
	require.Equal(t, 200, review.Code, review.Body.String())
	body := html.UnescapeString(review.Body.String())
	require.Contains(t, body, "separates this track from its shared recording for all profiles. No listen is deleted")
	require.Contains(t, body, "Second (ID 2): 1")
	require.Contains(t, body, "Empty (ID 3): 1")
	require.Contains(t, body, "Profiles with listens of the tracks that keep the recording")
	require.Contains(t, body, `href="/second/manage/track/61/edit"`)
	confirm := form(review, url.Values{"plan": {extract(review, "plan")}, "confirm": {"1"}})
	bad := url.Values{}
	maps.Copy(bad, confirm)
	bad.Set("csrf_token", "bad")
	require.Equal(t, 403, call("POST", "/second/manage/track/61/confirm", bad, a.cookie).Code)
	done := call("POST", "/second/manage/track/61/confirm", confirm, a.cookie)
	require.Equal(t, 303, done.Code, done.Body.String())
	require.Equal(t, "/second/track/61", done.Header().Get("Location"))
	sharedID, _ := recordingOf(60)
	separated, mbid := recordingOf(61)
	require.NotEqual(t, sharedID, separated)
	require.Empty(t, mbid)
	n, err := a.store.ProfileListenCount(ctx, 3)
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "no listen is deleted")

	// The separated track now has its own recording ID form.
	edit = call("GET", "/second/manage/track/61/edit", nil, a.cookie)
	require.Contains(t, edit.Body.String(), `/second/manage/track/61/recording-mbid`)
	// An MBID of another recording is refused with a reviewed merge offer, never a database error.
	taken := call("POST", "/second/manage/track/61/recording-mbid", form(edit, url.Values{"mbid": {owner}, "return_to": {"/second/manage/track/61/edit"}}), a.cookie)
	require.Equal(t, 409, taken.Code, taken.Body.String())
	require.Contains(t, taken.Body.String(), "already belongs to another recording")
	require.Contains(t, taken.Body.String(), `/second/manage/track/61/review?action=merge&amp;to=62&amp;clear_mbid=1`)

	corrected := "fa000000-0000-4000-8000-0000000000cc"
	edit = call("GET", "/second/manage/track/61/edit", nil, a.cookie)
	saved := call("POST", "/second/manage/track/61/recording-mbid", form(edit, url.Values{"mbid": {corrected}, "return_to": {"/second/manage/track/61/edit"}}), a.cookie)
	require.Equal(t, 303, saved.Code, saved.Body.String())
	_, mbid = recordingOf(61)
	require.Equal(t, corrected, mbid)

	// The offered merge clears the corrected ID first and joins the owner's recording.
	merge := call("GET", "/second/manage/track/61/review?action=merge&to=62&clear_mbid=1", nil, a.cookie)
	require.Equal(t, 200, merge.Code, merge.Body.String())
	require.Contains(t, html.UnescapeString(merge.Body.String()), "MusicBrainz ID is cleared first")
	done = call("POST", "/second/manage/track/61/confirm", form(merge, url.Values{"plan": {extract(merge, "plan")}, "confirm": {"1"}}), a.cookie)
	require.Equal(t, 303, done.Code, done.Body.String())
	ownerID, _ := recordingOf(62)
	merged, mbid := recordingOf(61)
	require.Equal(t, ownerID, merged)
	require.Equal(t, owner, mbid)
}
