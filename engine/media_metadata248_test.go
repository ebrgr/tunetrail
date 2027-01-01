package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestMediaMetadata248 exercises native forms, all roles, profile isolation and later automatic writes.
func TestMediaMetadata248(t *testing.T) {
	a := newProfileTestApp(t)
	require.NoError(t, a.store.Exec(`INSERT INTO artists(id) VALUES(801);
 INSERT INTO artist_aliases VALUES(801,'Fictional Ensemble','fixture',1);
 INSERT INTO releases(id,various_artists) VALUES(802,0);
 INSERT INTO release_aliases VALUES(802,'Fictional Release','fixture',1);
 INSERT INTO artist_releases VALUES(801,802,1);
 INSERT INTO tracks(id,release_id,duration) VALUES(803,802,180);
 INSERT INTO track_aliases VALUES(803,'Fictional Song','fixture',1);
 INSERT INTO recordings(id) VALUES(804);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(804,804,'Unheard Song');
 INSERT INTO artist_tracks VALUES(801,803,1);
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,803,1700000000,'248-root'),(2,803,1700000000,'248-owner');
 INSERT INTO metadata_sources(source,instance) VALUES('navidrome-subsonic','248-fixture');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) SELECT 2,801,id,'genre','Automatic Rock','2026-12-02' FROM metadata_sources WHERE instance='248-fixture';
 UPDATE users SET status='active',password=(SELECT password FROM users WHERE id=1) WHERE id=2`))
	session, err := a.store.SaveSession(t.Context(), 2, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	owner := session.ID.String()
	h, err := adminui.New(a.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), RequireSubmissionToken: true, DisableRateLimit: true})
	require.NoError(t, err)
	call := func(method, path, cookie string, values url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	path := "/second/manage/track/803/descriptive"
	for _, kind := range []string{"track/803", "album/802", "artist/801"} {
		target := "/second/manage/" + kind + "/descriptive"
		for _, cookie := range []string{owner, a.cookie} {
			w := call("GET", target, cookie, nil)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "metadata-review-form")
		}
		require.Equal(t, 401, call("GET", target, "", nil).Code)
		require.Equal(t, 401, call("POST", target, "", nil).Code)
		require.Equal(t, 403, call("POST", strings.Replace(target, "/second/", "/default/", 1), owner, nil).Code)
		require.Equal(t, 403, call("GET", strings.Replace(target, "/second/", "/default/", 1), owner, nil).Code)
	}
	require.Equal(t, 404, call("GET", "/second/manage/track/804/descriptive", owner, nil).Code)
	require.Equal(t, 404, call("GET", "/empty/manage/track/803/descriptive", a.cookie, nil).Code)
	page := call("GET", path, owner, nil)
	form := metadataReviewForm265(t, page.Body.String())
	require.Equal(t, "Automatic Rock", form.Get("artist:801:genre"))
	form.Set("artist:801:genre", "Manual Jazz; Ambient")
	form.Set("artist:801:tag", "Favorite, Quiet")
	form.Set("track:803:first_recording_date", "1999-03-02")
	form.Set("release:802:release_date", "2004-05")
	form.Set("artist:801:artist_origin_country", "br")
	saved := call("POST", path, owner, form)
	require.Equal(t, 303, saved.Code, saved.Body.String())
	require.Equal(t, "/second/track/803", saved.Header().Get("Location"))
	require.Equal(t, 409, call("POST", path, owner, form).Code)
	// An automatic update preserves every manual field and cannot enter another profile's display.
	require.NoError(t, a.store.Exec(`UPDATE descriptive_metadata SET value='Later Automatic Rock' WHERE profile_id=2 AND source_id IN(SELECT id FROM metadata_sources WHERE instance='248-fixture')`))
	values, err := a.store.DescriptiveValues(db.WithProfile(t.Context(), 2), "artist", 801)
	require.NoError(t, err)
	require.Contains(t, values, db.DescriptiveValue{Kind: "genre", Value: "Manual Jazz", Source: "manual"})
	for _, v := range values {
		require.NotEqual(t, "Later Automatic Rock", v.Value)
	}
	other, err := a.store.DescriptiveValues(db.WithProfile(t.Context(), 1), "artist", 801)
	require.NoError(t, err)
	require.Empty(t, other)
	rows, err := a.store.MetadataCharts(db.WithProfile(t.Context(), 2), db.Timeframe{Period: db.PeriodAllTime})
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, v := range rows {
		seen[v.Chart+":"+v.Value] = true
	}
	require.True(t, seen["genres:manual jazz"])
	require.True(t, seen["countries:BR"])
	require.True(t, seen["decades:1990s"])
	require.False(t, seen["genres:later automatic rock"])
	// Native retries retain user input and issue a fresh ticket after an invalid date.
	form = metadataReviewForm265(t, call("GET", path, owner, nil).Body.String())
	form.Set("release:802:release_date", "2026-02-30")
	bad := call("POST", path, owner, form)
	require.Equal(t, 400, bad.Code, bad.Body.String())
	require.Contains(t, bad.Body.String(), `value="2026-02-30"`)
	form = metadataReviewForm265(t, bad.Body.String())
	form.Set("release:802:release_date", "2004-05")
	form.Set("artist:801:genre", "")
	require.Equal(t, 303, call("POST", path, owner, form).Code)
	values, err = a.store.DescriptiveValues(db.WithProfile(t.Context(), 2), "artist", 801)
	require.NoError(t, err)
	require.Contains(t, values, db.DescriptiveValue{Kind: "genre", Value: "Later Automatic Rock", Source: "navidrome-subsonic"})
	// A no-op save does not turn the restored automatic value into a manual value.
	form = metadataReviewForm265(t, call("GET", path, owner, nil).Body.String())
	require.Equal(t, 303, call("POST", path, owner, form).Code)
	review, err := a.store.MetadataReview(t.Context(), 2, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: 803})
	require.NoError(t, err)
	for _, v := range review.Values {
		if v.Kind == "genre" {
			require.NotEqual(t, "manual", v.Source)
		}
	}
	for _, test := range []struct {
		name   string
		mutate func(url.Values)
		code   int
	}{
		{"csrf", func(f url.Values) { f.Del("csrf_token") }, 403},
		{"ticket", func(f url.Values) { f.Del("submission_token") }, 409},
		{"foreign", func(f url.Values) { f.Set("track:804:tag", "Foreign") }, 404},
		{"fingerprint", func(f url.Values) { f.Del("original:artist:801:tag") }, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := metadataReviewForm265(t, call("GET", path, owner, nil).Body.String())
			test.mutate(f)
			require.Equal(t, test.code, call("POST", path, owner, f).Code)
		})
	}
	// Root can edit another profile, but the target profile still must have heard the entity.
	for _, kind := range []struct{ route, field, value string }{{"album/802", "release:802:release_date", "1999"}, {"artist/801", "artist:801:tag", "Artist Manual"}} {
		target := fmt.Sprintf("/second/manage/%s/descriptive", kind.route)
		f := metadataReviewForm265(t, call("GET", target, a.cookie, nil).Body.String())
		f.Set(kind.field, kind.value)
		require.Equal(t, 303, call("POST", target, a.cookie, f).Code)
	}
	require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=2`))
	require.Equal(t, 404, call("GET", path, "", nil).Code)
	require.Equal(t, 200, call("GET", path, owner, nil).Code)
}
