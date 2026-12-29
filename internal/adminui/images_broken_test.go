package adminui_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// brokenImages18 is an administrator session over a catalog with a private image folder.
type brokenImages18 struct {
	store  *sqlite.Sqlite
	h      http.Handler
	cookie *http.Cookie
	// hits counts the requests that reached the fictional image server.
	hits   atomic.Int32
	server string
}

var csrf18 = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func newBrokenImages18(t *testing.T) *brokenImages18 {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, cfg.Load(func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return dir
		}
		return ""
	}, "test"))
	store, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	_, err = store.SaveUser(context.Background(), db.SaveUserOpts{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	languages, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(store, adminui.Options{Languages: languages, DisableRateLimit: true})
	require.NoError(t, err)
	f := &brokenImages18{store: store, h: h}
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		switch {
		case strings.HasPrefix(r.URL.Path, "/gone"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/busy"):
			http.Error(w, "fictional outage", http.StatusServiceUnavailable)
		default:
			_, _ = w.Write(picture.Bytes())
		}
	}))
	t.Cleanup(server.Close)
	f.server = server.URL
	login := f.call("GET", "/login", nil)
	f.cookie = login.Result().Cookies()[0]
	logged := f.call("POST", "/admin/login", url.Values{"csrf_token": {csrf18.FindStringSubmatch(login.Body.String())[1]}, "username": {"admin"}, "password": {"original-password"}})
	require.Equal(t, 303, logged.Code)
	for _, c := range logged.Result().Cookies() {
		if c.MaxAge >= 0 && c.Value != "" {
			f.cookie = c
		}
	}
	return f
}

func (f *brokenImages18) call(method, path string, values url.Values, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
	if values != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, name := range headers {
		r.Header.Set(name, "1")
	}
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

// setCover records a cover from source; stored tells whether its file exists.
func (f *brokenImages18) setCover(t *testing.T, table string, id int32, source string, stored bool) uuid.UUID {
	t.Helper()
	cover := uuid.New()
	require.NoError(t, f.store.Exec(`UPDATE `+table+` SET image=?, image_source=nullif(?, '') WHERE id=?`, cover.String(), source, id))
	if stored {
		var picture bytes.Buffer
		require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))))
		require.NoError(t, imagecache.SaveImage(cover, &picture))
	}
	return cover
}

// row18 returns the list entry of one item, or "" when the item is not listed.
func row18(page, name string) string {
	for _, entry := range strings.Split(page, "<li>")[1:] {
		entry, _, _ = strings.Cut(entry, "</li>")
		if strings.Contains(entry, ">"+name+"</a>") {
			return entry
		}
	}
	return ""
}

// TestHealthImagesListsBrokenCovers covers the three reasons, the items that must stay out, the
// search from the list, and that opening the list contacts no address (#18).
func TestHealthImagesListsBrokenCovers(t *testing.T) {
	ctx := t.Context()
	f := newBrokenImages18(t)
	names := []string{"Shown", "None", "Lost", "Dead", "Outage", "Upload"}
	ids := map[string][2]int32{}
	for _, name := range names {
		artist, err := f.store.SaveArtist(ctx, db.SaveArtistOpts{Name: name})
		require.NoError(t, err)
		album, err := f.store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: name, ArtistIDs: []int32{artist.ID}})
		require.NoError(t, err)
		ids[name] = [2]int32{artist.ID, album.ID}
	}
	covers := map[string]uuid.UUID{}
	for k, table := range []string{"artists", "releases"} {
		f.setCover(t, table, ids["Shown"][k], f.server+"/shown", true)
		f.setCover(t, table, ids["Lost"][k], f.server+"/lost", false)
		covers[table+"dead"] = f.setCover(t, table, ids["Dead"][k], f.server+"/gone", false)
		covers[table+"outage"] = f.setCover(t, table, ids["Outage"][k], f.server+"/busy", false)
		covers[table+"upload"] = f.setCover(t, table, ids["Upload"][k], "User Upload", false)
		// Showing the item is what tries the address, as the image route does.
		require.Error(t, imagecache.DownloadRecordedImage(ctx, covers[table+"dead"], f.server+"/gone"))
		require.Error(t, imagecache.DownloadRecordedImage(ctx, covers[table+"outage"], f.server+"/busy"))
	}
	for k, kind := range []string{"artist", "album"} {
		list := "/admin/health?profile=1&tab=images&kind=" + kind
		f.hits.Store(0)
		page := f.call("GET", list, nil).Body.String()
		require.Zero(t, f.hits.Load(), "the list contacted an image address")
		require.Contains(t, page, "Artists: ")
		require.Contains(t, page, "Albums: 5")
		require.Empty(t, row18(page, "Shown"))
		for name, reason := range map[string]string{"None": "none", "Lost": "file", "Dead": "address", "Outage": "file", "Upload": "file"} {
			require.Contains(t, row18(page, name), `data-image-reason="`+reason+`"`, name)
		}
		// The text must also be true for an image that an import recorded without downloading.
		require.Contains(t, row18(page, "Lost"), "The image file is not on this server")
		require.Contains(t, page, "such as one recorded by an import, is downloaded when the item is opened")
		require.Contains(t, row18(page, "Lost"), "Search image")
		// An upload is never replaced by a search, so only a new upload is offered.
		require.NotContains(t, row18(page, "Upload"), "Search image")
		require.Contains(t, row18(page, "Upload"), "Upload image")

		search := func(name string) string {
			form := url.Values{"csrf_token": {csrf18.FindStringSubmatch(page)[1]}, "kind": {kind}, "id": {fmt.Sprint(ids[name][k])}, "after": {"0"}}
			done := f.call("POST", "/admin/health/image-refetch?profile=1", form)
			require.Equal(t, 303, done.Code)
			return f.call("GET", done.Header().Get("Location"), nil).Body.String()
		}
		// No provider is configured here: the lost file comes back from its own address.
		result := search("Lost")
		require.Contains(t, result, "Image saved for Lost.")
		require.Empty(t, row18(result, "Lost"))
		result = search("Dead")
		require.Contains(t, result, "No source returned an image for Dead")
		require.Contains(t, row18(result, "Dead"), `data-image-reason="address"`)
		require.Contains(t, search("Upload"), "so it is kept")

		table := []string{"artists", "releases"}[k]
		record, err := f.store.ImageRecord(ctx, kind, ids["Upload"][k])
		require.NoError(t, err)
		require.Equal(t, covers[table+"upload"].String(), record.Image)
	}
}

// TestHealthImagesPagesAcrossReasons keeps the pages complete when shown items are in between.
func TestHealthImagesPagesAcrossReasons(t *testing.T) {
	ctx := t.Context()
	f := newBrokenImages18(t)
	want := map[string]bool{}
	for i := range 65 {
		name := fmt.Sprintf("Artist %02d", i)
		artist, err := f.store.SaveArtist(ctx, db.SaveArtistOpts{Name: name})
		require.NoError(t, err)
		if i%3 != 0 {
			f.setCover(t, "artists", artist.ID, f.server, i%3 == 1)
		}
		want[name] = i%3 != 1
	}
	next, pages := "/admin/health?profile=1&tab=images", 0
	seen := map[string]int{}
	for link := regexp.MustCompile(`href="([^"]+after=\d+)"`); next != ""; pages++ {
		page := f.call("GET", next, nil).Body.String()
		for name := range want {
			if row18(page, name) != "" {
				seen[name]++
			}
		}
		next = ""
		if found := link.FindStringSubmatch(page); found != nil {
			next = strings.ReplaceAll(found[1], "&amp;", "&")
		}
	}
	require.Equal(t, 3, pages)
	for name, listed := range want {
		require.Equal(t, listed, seen[name] == 1, name)
	}
}

// TestArtworkResultAppearsOnce checks the server side of the single result message: one in the
// dialog fragment and one, with its live role, on the page used without JavaScript (#18).
func TestArtworkResultAppearsOnce(t *testing.T) {
	ctx := t.Context()
	f := newBrokenImages18(t)
	artist, err := f.store.SaveArtist(ctx, db.SaveArtistOpts{Name: "Quiet"})
	require.NoError(t, err)
	profile, err := f.store.GetListeningProfileByID(ctx, 1)
	require.NoError(t, err)
	base := fmt.Sprintf("/%s/manage/artist/%d", profile.Slug, artist.ID)
	page := f.call("GET", base+"/image", nil).Body.String()
	form := url.Values{"csrf_token": {csrf18.FindStringSubmatch(page)[1]}, "profile_id": {"1"}, "profile_slug": {profile.Slug}}

	dialog := f.call("POST", base+"/artwork-refetch", form, "X-TuneTrail-Partial", "X-TuneTrail-Dialog").Body.String()
	require.Equal(t, 1, strings.Count(dialog, "No source returned an image for Quiet"))
	require.Equal(t, 1, strings.Count(dialog, "data-section-message"))

	done := f.call("POST", base+"/artwork-refetch", form)
	require.Equal(t, 303, done.Code)
	plain := f.call("GET", done.Header().Get("Location"), nil).Body.String()
	require.Equal(t, 1, strings.Count(plain, "No source returned an image for Quiet"))
	require.Regexp(t, `class="message message-warning" role="status"[^>]*>No source returned`, plain)
}
