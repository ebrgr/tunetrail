package engine_test

import (
	"bytes"
	"html"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestRunningServerIdentifiesImageDownloads drives the server that engine.Run started, so it covers the
// real wiring of the image cache and of artwork added from an address. The fake host refuses every
// other client, as Wikimedia does: a missing identification would only show as a missing cover (#145).
func TestRunningServerIdentifiesImageDownloads(t *testing.T) {
	login(t)
	var cover bytes.Buffer
	require.NoError(t, png.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 16, 16))))
	agents := make(chan string, 8)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents <- r.UserAgent()
		// TestMain loads the configuration with the version "test".
		if r.UserAgent() != "TuneTrail/test ( https://github.com/ebrgr/tunetrail )" {
			http.Error(w, "identify your client", http.StatusForbidden)
			return
		}
		_, _ = w.Write(cover.Bytes())
	}))
	defer source.Close()

	const album, base = 14500, "/default/manage/album/14500"
	old := uuid.New()
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM tracks WHERE id=14500`, `DELETE FROM releases WHERE id=14500`, `DELETE FROM artists WHERE id=14500`} {
			require.NoError(t, store.Exec(q))
		}
	})
	for _, q := range []string{
		`INSERT INTO artists(id) VALUES(14500)`,
		`INSERT INTO artist_aliases VALUES(14500,'Identified Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(14500,0)`,
		`INSERT INTO release_aliases VALUES(14500,'Identified Album','User',1)`,
		`INSERT INTO artist_releases VALUES(14500,14500,1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(14500,14500,60)`,
		`INSERT INTO track_aliases VALUES(14500,'Identified Track','User',1)`,
		`INSERT INTO artist_tracks VALUES(14500,14500,1)`,
		`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,14500,1700014500)`,
	} {
		require.NoError(t, store.Exec(q))
	}
	require.NoError(t, store.Exec(`UPDATE releases SET image=?, image_source=? WHERE id=?`, old.String(), source.URL, album))

	get := func(path, contentType string) string {
		t.Helper()
		response, err := makeAuthRequest(t, session, http.MethodGet, path, nil)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.StatusCode, "%s", body)
		require.Contains(t, response.Header.Get("Content-Type"), contentType)
		return string(body)
	}

	// The image cache downloads a saved cover whose file is missing. A refused download is answered
	// with the default picture, which is an SVG.
	get("/image/"+old.String()+"/64x64.webp", "image/webp")
	require.Len(t, agents, 1)

	// The form that adds a cover from an address.
	page := get(base+"/image", "text/html")
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, name := range []string{"csrf_token", "submission_token", "profile_id", "profile_slug", "return_to"} {
		value := regexp.MustCompile(`name="` + name + `"\s+value="([^"]*)"`).FindStringSubmatch(page)
		require.Len(t, value, 2, name)
		require.NoError(t, form.WriteField(name, html.UnescapeString(value[1])))
	}
	require.NoError(t, form.WriteField("image_url", source.URL))
	require.NoError(t, form.Close())
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host()+base+"/artwork", &body)
	require.NoError(t, err)
	request.Header.Set("Content-Type", form.FormDataContentType())
	request.Header.Set("Origin", host())
	request.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session})
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Len(t, agents, 2)
	var saved string
	require.NoError(t, store.QueryRow(`SELECT image FROM releases WHERE id=?`, album).Scan(&saved))
	require.NotEqual(t, old.String(), saved, "the cover from the address was not saved")
}
