package adminui_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestHealthImagesTab308 covers the Images tab and both lookup controls. No image provider is
// initialized in this package, so a lookup answers "not found" without any network call.
func TestHealthImagesTab308(t *testing.T) {
	ctx := t.Context()
	configDir := t.TempDir()
	require.NoError(t, cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return configDir
		}
		return ""
	}, "test"))
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	for _, user := range []db.SaveUserOpts{
		{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin},
		{Username: "owner", Password: "original-password", Role: models.UserRoleUser},
	} {
		_, err = s.SaveUser(ctx, user)
		require.NoError(t, err)
	}
	var artists []int32
	for i := range 22 {
		artist, err := s.SaveArtist(ctx, db.SaveArtistOpts{Name: fmt.Sprintf("Fictional artist %02d", i)})
		require.NoError(t, err)
		artists = append(artists, artist.ID)
	}
	album, err := s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Fictional album", ArtistIDs: artists[:1]})
	require.NoError(t, err)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{Languages: catalog, DisableRateLimit: true})
	require.NoError(t, err)

	token := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	// session signs one account in and returns a caller bound to its cookie.
	session := func(username string) func(method, path, language string, values url.Values) *httptest.ResponseRecorder {
		var cookie *http.Cookie
		call := func(method, path, language string, values url.Values) *httptest.ResponseRecorder {
			var body io.Reader
			if values != nil {
				body = strings.NewReader(values.Encode())
			}
			r := httptest.NewRequest(method, path, body)
			if values != nil {
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			if cookie != nil {
				r.AddCookie(cookie)
			}
			if language != "" {
				r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: language})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		if username == "" {
			return call
		}
		login := call("GET", "/login", "", nil)
		cookie = login.Result().Cookies()[0]
		logged := call("POST", "/admin/login", "", url.Values{"csrf_token": {token.FindStringSubmatch(login.Body.String())[1]}, "username": {username}, "password": {"original-password"}})
		require.Equal(t, 303, logged.Code)
		for _, c := range logged.Result().Cookies() {
			if c.MaxAge >= 0 && c.Value != "" {
				cookie = c
			}
		}
		return call
	}
	anonymous, root, owner := session(""), session("admin"), session("owner")

	// Without catalog management there is no tab, page or action, even on the own profile.
	page := owner("GET", "/admin/health?profile=2", "", nil)
	require.Equal(t, 200, page.Code)
	require.NotContains(t, page.Body.String(), "tab=images")
	require.Equal(t, 403, owner("GET", "/admin/health?profile=2&tab=images", "", nil).Code)
	ownerToken := token.FindStringSubmatch(owner("GET", "/admin/health?profile=2&tab=reviews", "", nil).Body.String())
	require.Len(t, ownerToken, 2)
	form := url.Values{"csrf_token": {ownerToken[1]}, "kind": {"artist"}, "id": {fmt.Sprint(artists[0])}, "after": {"0"}}
	require.Equal(t, 403, owner("POST", "/admin/health/image-refetch?profile=2", "", form).Code)
	require.NotContains(t, anonymous("GET", "/admin/health?profile=1&tab=images", "", nil).Body.String(), "Fictional artist")

	require.Contains(t, root("GET", "/admin/health?profile=1", "", nil).Body.String(), "tab=images")
	first := root("GET", "/admin/health?profile=1&tab=images", "", nil).Body.String()
	require.Contains(t, first, "Missing images")
	require.Contains(t, first, "Artists: 22")
	require.Contains(t, first, "Albums: 1")
	require.Contains(t, first, `aria-label="Search for an image of Fictional artist 00"`)
	require.NotContains(t, first, "Fictional artist 20")
	// The catalog list shows neither the profile selector nor the profile badges.
	require.NotContains(t, first, `class="health-profile"`)
	require.NotContains(t, first, `class="ingestion-health-badges"`)
	second := root("GET", fmt.Sprintf("/admin/health?profile=1&tab=images&after=%d", artists[19]), "", nil).Body.String()
	require.Contains(t, second, "Fictional artist 21")
	require.NotContains(t, second, "Fictional artist 19")
	require.NotContains(t, second, "after="+fmt.Sprint(artists[21]))
	albums := root("GET", "/admin/health?profile=1&tab=images&kind=album", "pt-BR", nil).Body.String()
	require.Contains(t, albums, "Imagens ausentes")
	require.Contains(t, albums, "Uma imagem que não está neste servidor, como a registrada por uma importação")
	require.Contains(t, albums, `aria-label="Buscar imagem de Fictional album"`)
	require.Equal(t, 400, root("GET", "/admin/health?profile=1&tab=images&kind=track", "", nil).Code)
	require.Equal(t, 400, root("GET", "/admin/health?profile=1&tab=images&after=x", "", nil).Code)

	form.Set("csrf_token", token.FindStringSubmatch(first)[1])
	form.Set("after", fmt.Sprint(artists[1]))
	done := root("POST", "/admin/health/image-refetch?profile=1", "", form)
	require.Equal(t, 303, done.Code)
	require.Equal(t, fmt.Sprintf("/admin/health?profile=1&tab=images&kind=artist&after=%d", artists[1]), done.Header().Get("Location"))
	result := root("GET", done.Header().Get("Location"), "", nil).Body.String()
	require.Contains(t, result, "No source returned an image for Fictional artist 00")
	require.Contains(t, result, "message-warning")
	form.Set("csrf_token", "forged")
	require.Equal(t, 403, root("POST", "/admin/health/image-refetch?profile=1", "", form).Code)

	// The artwork task offers the lookup by the origin of the current cover.
	profile, err := s.GetListeningProfileByID(ctx, 1)
	require.NoError(t, err)
	task := fmt.Sprintf("/%s/manage/album/%d/image", profile.Slug, album.ID)
	missing := root("GET", task, "", nil).Body.String()
	require.Contains(t, missing, "Search for the image again")
	require.NotContains(t, missing, "replaces the current image")
	// The search tries the stored address again; a closed local port keeps that failure inside this computer (#159).
	require.NoError(t, s.Exec(`UPDATE releases SET image='11111111-1111-4111-8111-111111111111', image_source='https://127.0.0.1:1/a.jpg' WHERE id=?`, album.ID))
	replace := root("GET", task, "", nil).Body.String()
	require.Contains(t, replace, "replaces the current image")
	posted := root("POST", strings.TrimSuffix(task, "/image")+"/artwork-refetch", "", url.Values{
		"csrf_token": {token.FindStringSubmatch(replace)[1]}, "profile_id": {"1"}, "profile_slug": {profile.Slug}})
	require.Equal(t, 303, posted.Code, posted.Body.String())
	require.Equal(t, task, posted.Header().Get("Location"))
	require.Contains(t, root("GET", task, "", nil).Body.String(), "No source returned an image for Fictional album")
	require.NoError(t, s.Exec(`UPDATE releases SET image_source='User Upload' WHERE id=?`, album.ID))
	kept := root("GET", task, "", nil).Body.String()
	require.NotContains(t, kept, "artwork-refetch")
	require.Contains(t, kept, "so it is not searched again")
}
