package catalog

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// refetchFixture serves one fictional picture, and 404 for /missing, over a two-item catalog.
func refetchFixture(t *testing.T) (*sqlite.Sqlite, int32, int32, string) {
	t.Helper()
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(picture.Bytes())
	}))
	t.Cleanup(server.Close)
	store, artists, albums := fictionalCatalog(t, 1)
	return store, artists[0], albums[0], server.URL
}

// answerWith makes both providers return source, running during first (the lookup window).
func answerWith(source string, during func()) *images.Registry {
	answer := func() (string, error) {
		if during != nil {
			during()
		}
		return source, nil
	}
	return fixtureImages(imageFixture{
		artist: func(context.Context, images.ArtistImageOpts) (string, error) { return answer() },
		album:  func(context.Context, images.AlbumImageOpts) (string, error) { return answer() },
	})
}

// setCover stores a cover with a cached file; an empty source is written as NULL.
func setCover(t *testing.T, store *sqlite.Sqlite, kind string, id int32, source string) uuid.UUID {
	t.Helper()
	cover := uuid.New()
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	require.NoError(t, TestCache.SaveImage(cover, &picture))
	t.Cleanup(func() { _ = TestCache.DeleteImage(cover) })
	query := `UPDATE artists SET image=?, image_source=nullif(?, '') WHERE id=?`
	if kind == "album" {
		query = `UPDATE releases SET image=?, image_source=nullif(?, '') WHERE id=?`
	}
	require.NoError(t, store.Exec(query, cover.String(), source, id))
	return cover
}

func cached(id uuid.UUID) bool {
	_, err := os.Stat(TestCache.BuildImagePath(id, imagecache.ImageSizeSource))
	return err == nil
}

func record(t *testing.T, store *sqlite.Sqlite, kind string, id int32) db.ImageRecord {
	t.Helper()
	got, err := store.ImageRecord(context.Background(), kind, id)
	require.NoError(t, err)
	return got
}

// refetch runs one lookup and removes whatever it stored once the test ends.
func refetch(t *testing.T, store *sqlite.Sqlite, sources *images.Registry, kind string, id int32, hold func() bool) RefetchOutcome {
	t.Helper()
	outcome, err := RefetchImage(context.Background(), store, sources, TestCache, kind, id, hold)
	require.NoError(t, err)
	if stored, parseErr := uuid.Parse(record(t, store, kind, id).Image); parseErr == nil {
		t.Cleanup(func() { _ = TestCache.DeleteImage(stored) })
	}
	return outcome
}

// TestRefetchImageSavesAndReplaces covers an item without image and a cover chosen by address.
func TestRefetchImageSavesAndReplaces(t *testing.T) {
	store, artist, album, server := refetchFixture(t)
	for kind, id := range map[string]int32{"artist": artist, "album": album} {
		sources := answerWith(server+"/first", nil)
		require.Equal(t, RefetchSaved, refetch(t, store, sources, kind, id, nil), kind)
		first := record(t, store, kind, id)
		require.Equal(t, server+"/first", first.Source)
		require.True(t, cached(uuid.MustParse(first.Image)))

		// The same address with its file in place changes nothing.
		require.Equal(t, RefetchUnchanged, refetch(t, store, sources, kind, id, nil))
		require.Equal(t, first, record(t, store, kind, id))

		// A lost file is fetched again under a new ID.
		require.NoError(t, TestCache.DeleteImage(uuid.MustParse(first.Image)))
		require.Equal(t, RefetchSaved, refetch(t, store, sources, kind, id, nil))
		require.NotEqual(t, first.Image, record(t, store, kind, id).Image)

		sources = answerWith(server+"/second", nil)
		require.Equal(t, RefetchSaved, refetch(t, store, sources, kind, id, nil))
		require.Equal(t, server+"/second", record(t, store, kind, id).Source)
	}
}

// TestRefetchImageKeepsProtectedCovers never asks the providers about an upload or an unknown
// origin, and the store refuses to write over them even if asked.
func TestRefetchImageKeepsProtectedCovers(t *testing.T) {
	store, artist, album, server := refetchFixture(t)
	for kind, id := range map[string]int32{"artist": artist, "album": album} {
		for _, source := range []string{ImageSourceUserUpload, "", "legacy"} {
			cover := setCover(t, store, kind, id, source)
			before := record(t, store, kind, id)
			sources := answerWith(server+"/first", func() { t.Error("a protected cover was looked up") })
			require.Equal(t, RefetchProtected, refetch(t, store, sources, kind, id, nil), source)
			saved, err := store.ReplaceFetchedImage(context.Background(), kind, id, before.Image, uuid.New(), server)
			require.NoError(t, err)
			require.False(t, saved, source)
			require.Equal(t, before, record(t, store, kind, id))
			require.True(t, cached(cover))
		}
	}
}

// TestRefetchImageKeepsCurrentOnFailure keeps the cover when nothing usable comes back.
func TestRefetchImageKeepsCurrentOnFailure(t *testing.T) {
	store, artist, _, server := refetchFixture(t)
	cover := setCover(t, store, "artist", artist, server+"/old")
	before := record(t, store, "artist", artist)

	sources := answerWith("", nil)
	require.Equal(t, RefetchNotFound, refetch(t, store, sources, "artist", artist, nil))
	sources = answerWith(server+"/missing", nil)
	require.Equal(t, RefetchDownloadFailed, refetch(t, store, sources, "artist", artist, nil))
	sources = answerWith(server+"/new", nil)
	require.Equal(t, RefetchBusy, refetch(t, store, sources, "artist", artist, func() bool { return true }))

	release, err := TestCache.ReservePublication(context.Background(), cover)
	require.NoError(t, err)
	require.Equal(t, RefetchBusy, refetch(t, store, sources, "artist", artist, nil))
	release()

	require.Equal(t, before, record(t, store, "artist", artist))
	require.True(t, cached(cover))
}

// TestRefetchImageUploadDuringLookup lets an upload made while the providers answer win.
func TestRefetchImageUploadDuringLookup(t *testing.T) {
	store, _, album, server := refetchFixture(t)
	for _, start := range []string{"", server + "/old"} {
		require.NoError(t, store.Exec(`UPDATE releases SET image=NULL, image_source=NULL WHERE id=?`, album))
		if start != "" {
			setCover(t, store, "album", album, start)
		}
		var upload uuid.UUID
		sources := answerWith(server+"/new", func() { upload = setCover(t, store, "album", album, ImageSourceUserUpload) })
		require.Equal(t, RefetchBusy, refetch(t, store, sources, "album", album, nil), start)
		require.Equal(t, db.ImageRecord{Image: upload.String(), Source: ImageSourceUserUpload}, record(t, store, "album", album))
	}
}

// TestRefetchImageSparesAvatarsAndUploads runs the collector after a replacement: only the
// replaced cover loses its file.
func TestRefetchImageSparesAvatarsAndUploads(t *testing.T) {
	store, artist, album, server := refetchFixture(t)
	upload := setCover(t, store, "artist", artist, ImageSourceUserUpload)
	old := setCover(t, store, "album", album, server+"/old")
	avatar := uuid.New()
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	require.NoError(t, TestCache.SaveImage(avatar, &picture))
	t.Cleanup(func() { _ = TestCache.DeleteImage(avatar) })
	_, err := store.SaveUser(context.Background(), db.SaveUserOpts{Username: "fictional", Password: "original-password"})
	require.NoError(t, err)
	require.NoError(t, store.Exec(`UPDATE listening_profiles SET avatar_image_id=?`, avatar.String()))

	sources := answerWith(server+"/new", nil)
	require.Equal(t, RefetchSaved, refetch(t, store, sources, "album", album, nil))
	require.NoError(t, PruneOrphanedImages(context.Background(), store, TestCache))

	require.True(t, cached(avatar))
	require.True(t, cached(upload))
	require.True(t, cached(uuid.MustParse(record(t, store, "album", album).Image)))
	require.False(t, cached(old))
	var kept string
	require.NoError(t, store.QueryRow(`SELECT avatar_image_id FROM listening_profiles LIMIT 1`).Scan(&kept))
	require.Equal(t, avatar.String(), kept)
}

// TestRefetchImageRestoresLostFile brings a cover back from its own address when no provider
// answers, keeps its network restriction, and remembers an address that is dead (#18).
func TestRefetchImageRestoresLostFile(t *testing.T) {
	store, artist, album, server := refetchFixture(t)
	for kind, id := range map[string]int32{"artist": artist, "album": album} {
		sources := answerWith("", nil)
		lost := setCover(t, store, kind, id, server+"/old")
		require.NoError(t, TestCache.DeleteImage(lost))
		require.Equal(t, RefetchSaved, refetch(t, store, sources, kind, id, nil), kind)
		restored := record(t, store, kind, id)
		require.Equal(t, server+"/old", restored.Source)
		require.True(t, cached(uuid.MustParse(restored.Image)))

		dead := setCover(t, store, kind, id, server+"/missing")
		before := record(t, store, kind, id)
		require.NoError(t, TestCache.DeleteImage(dead))
		require.Equal(t, RefetchNotFound, refetch(t, store, sources, kind, id, nil))
		require.Equal(t, imagecache.AddressGone, TestCache.RecordedFileState(dead))
		require.Equal(t, before, record(t, store, kind, id))
		// The provider may still give the same dead address, or a new one that works.
		sources = answerWith(server+"/missing", nil)
		require.Equal(t, RefetchDownloadFailed, refetch(t, store, sources, kind, id, nil))
		sources = answerWith(server+"/new", nil)
		require.Equal(t, RefetchSaved, refetch(t, store, sources, kind, id, nil))

		// An imported address stays limited to public networks, so this local server is refused.
		sources = answerWith("", nil)
		imported := setCover(t, store, kind, id, imagefetch.PublicSource(server+"/old"))
		require.NoError(t, TestCache.DeleteImage(imported))
		require.Equal(t, RefetchNotFound, refetch(t, store, sources, kind, id, nil))
		require.Equal(t, imagecache.FileMissing, TestCache.RecordedFileState(imported))

		// An upload that lost its file is still never replaced.
		upload := setCover(t, store, kind, id, ImageSourceUserUpload)
		require.NoError(t, TestCache.DeleteImage(upload))
		sources = answerWith(server+"/new", func() { t.Error("an upload was looked up") })
		require.Equal(t, RefetchProtected, refetch(t, store, sources, kind, id, nil))
	}
}
