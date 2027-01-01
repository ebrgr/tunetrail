package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

func TestAdminUIImportExport(t *testing.T) {
	a := newProfileTestApp(t)
	h, err := adminui.New(a.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), MusicBrainz: &mbz.MbzErrorCaller{}, TempDir: t.TempDir()})
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/admin?profile=2", nil)
	req.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	page := httptest.NewRecorder()
	h.ServeHTTP(page, req)
	require.Equal(t, 200, page.Code)
	m := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, m, 2)
	token := m[1]
	upload := func(csrf string) *httptest.ResponseRecorder {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		require.NoError(t, w.WriteField("csrf_token", csrf))
		require.NoError(t, w.WriteField("profile_slug", "second"))
		require.NoError(t, w.WriteField("profile_name", "Second"))
		require.NoError(t, w.WriteField("confirm", "1"))
		require.NoError(t, w.WriteField("format", "spotify"))
		f, e := w.CreateFormFile("file", "fictional.json")
		require.NoError(t, e)
		_, e = f.Write([]byte(`[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Synthetic Track","master_metadata_album_artist_name":"Synthetic Artist","master_metadata_album_album_name":"Synthetic Album","reason_end":"trackdone"}]`))
		require.NoError(t, e)
		require.NoError(t, w.Close())
		r := httptest.NewRequest("POST", "/admin/profile/2/import", &b)
		r.Header.Set("Content-Type", w.FormDataContentType())
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		return out
	}
	require.Equal(t, 403, upload("invalid").Code)
	out := upload(token)
	require.Equal(t, 303, out.Code, out.Body.String())
	require.Equal(t, "/admin?section=import&profile=2", out.Header().Get("Location"))
	req = httptest.NewRequest("GET", "/admin?section=import&profile=2", nil)
	req.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	page = httptest.NewRecorder()
	h.ServeHTTP(page, req)
	require.Contains(t, page.Body.String(), "Pending: 1")
	resolveFixtureHistory(t, a)
	req = httptest.NewRequest("GET", "/admin/profile/2/export", nil)
	req.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
	out = httptest.NewRecorder()
	h.ServeHTTP(out, req)
	require.Equal(t, 200, out.Code)
	require.Contains(t, out.Header().Get("Cache-Control"), "no-store")
	require.Contains(t, out.Header().Get("Content-Disposition"), "attachment")
	require.Contains(t, out.Header().Get("Content-Disposition"), "tunetrail_export.json") // ISSUE-111
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(out.Body.Bytes(), &doc))
	require.Len(t, doc.Listens, 1)
	req = httptest.NewRequest("GET", "/admin/profile/2/export", nil)
	out = httptest.NewRecorder()
	h.ServeHTTP(out, req)
	require.Equal(t, 401, out.Code, fmt.Sprint(out.Body))

	// A deferred FK makes active admission fail specifically at commit.
	require.NoError(t, a.store.Exec(`DELETE FROM ingest_events WHERE profile_id=2;
		CREATE TABLE panel_test_fk(id INTEGER REFERENCES listening_profiles(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER panel_test_commit AFTER INSERT ON ingest_events
		BEGIN INSERT INTO panel_test_fk VALUES(-1); END`))
	m = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, m, 2)
	out = upload(m[1])
	require.Equal(t, http.StatusServiceUnavailable, out.Code, out.Body.String())
	require.Equal(t, "1", out.Header().Get("Retry-After"))
	n, err := a.store.Count(`SELECT count(*) FROM ingest_events WHERE profile_id=2`)
	require.NoError(t, err)
	require.Zero(t, n)
}
