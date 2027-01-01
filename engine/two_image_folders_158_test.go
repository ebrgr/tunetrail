package engine

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// installation158 is one wired server with an image folder of its own.
type installation158 struct {
	*profileTestApp
	root    string
	cache   *imagecache.Cache
	imports *importer.Importer
}

func newInstallation158(t *testing.T) *installation158 {
	t.Helper()
	root := t.TempDir()
	cache := imagecache.New(root)
	imports := &importer.Importer{ConfigDir: root, Images: cache}
	return &installation158{newProfileTestAppOver(t, &mbz.MbzErrorCaller{}, cache, imports, nil), root, cache, imports}
}

// covers lists the image IDs stored in the folder of the installation, read from the disk.
func (i *installation158) covers(t *testing.T) (ids []string) {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(i.root, imagecache.ImageCacheDir, "*", "*", "source.webp"))
	require.NoError(t, err)
	for _, file := range found {
		ids = append(ids, filepath.Base(filepath.Dir(file)))
	}
	return ids
}

// albumCover returns the cover that the only album of the installation records.
func (i *installation158) albumCover(t *testing.T) string {
	t.Helper()
	var id string
	require.NoError(t, i.store.QueryRow(`SELECT coalesce(image,'') FROM releases`).Scan(&id))
	return id
}

// restore158 loads an image package the supported way: the startup import finds it in the import
// folder of the installation and archives it there.
func restore158(t *testing.T, i *installation158, data []byte) {
	t.Helper()
	dir := filepath.Join(i.root, "import", "2")
	require.NoError(t, os.MkdirAll(dir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tunetrail_package.zip"), data, 0600))
	nop := zerolog.Nop()
	require.False(t, RunImporter(&nop, i.store, &mbz.MbzErrorCaller{}, i.imports))
	require.NoFileExists(t, filepath.Join(dir, "tunetrail_package.zip"))
	require.FileExists(t, filepath.Join(i.root, "import_complete", "2", "tunetrail_package.zip"))
}

// TestTwoImageFoldersInOneProcess158 runs two installations side by side, each with its own image
// folder, which the former global folder did not allow. Every path that saves or reads a cover
// must use the folder of its own installation: the upload page, the image address, the item page,
// the export with covers, the startup import of an image package and the orphan collection.
func TestTwoImageFoldersInOneProcess158(t *testing.T) {
	a, b := newInstallation158(t), newInstallation158(t)
	shared := &installation158{root: cfg.ConfigDir()}
	before := shared.covers(t)
	for _, statement := range []string{
		`INSERT INTO artists(id) VALUES(10)`,
		`INSERT INTO artist_aliases VALUES(10,'Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(11,0)`,
		`INSERT INTO release_aliases VALUES(11,'Album','User',1)`,
		`INSERT INTO artist_releases VALUES(10,11,1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(12,11,60)`,
		`INSERT INTO track_aliases VALUES(12,'Song','User',1)`,
		`INSERT INTO artist_tracks VALUES(10,12,1)`,
		`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(2,12,1700000000,'first')`,
	} {
		require.NoError(t, a.store.Exec(statement))
	}

	// The upload page of the first installation saves in its folder and nowhere else.
	base := "/second/manage/album/11"
	out := artworkPost152(t, a.profileTestApp, base+"/image", base+"/artwork")
	require.Equal(t, 303, out.Code, out.Body.String())
	uploaded := a.albumCover(t)
	require.NotEmpty(t, uploaded)
	require.Equal(t, []string{uploaded}, a.covers(t))
	require.Empty(t, b.covers(t))

	// The image address and the item page read the same folder the upload wrote to.
	address := "/image/" + uploaded + "/128x128.webp"
	served := taskRequest139(a.profileTestApp, "GET", address, a.cookie, nil, nil)
	require.Equal(t, 200, served.Code, served.Body.String())
	require.Equal(t, "image/webp", served.Header().Get("Content-Type"))
	elsewhere := taskRequest139(b.profileTestApp, "GET", address, b.cookie, nil, nil)
	require.NotEqual(t, "image/webp", elsewhere.Header().Get("Content-Type"))
	page := taskRequest139(a.profileTestApp, "GET", "/second/album/11", a.cookie, nil, nil)
	require.Equal(t, 200, page.Code, page.Body.String())
	require.Contains(t, page.Body.String(), "--media-accent:#")
	require.NotContains(t, page.Body.String(), "--media-accent:#253044", "the page did not find the colour of the cover")

	// The export with covers reads that folder too.
	exported := a.request("GET", "/apis/tunetrail/v1/profiles/second/export?images=1", "", "", true)
	require.Equal(t, 200, exported.Code, exported.Body.String())
	_, manifest := members103(t, exported.Body.Bytes())
	require.Len(t, manifest.Images, 1)

	// The second installation restores the package into its own folder. The first one keeps
	// exactly what it had.
	restore158(t, b, exported.Body.Bytes())
	restored := b.albumCover(t)
	require.NotEmpty(t, restored)
	require.NotEqual(t, uploaded, restored)
	require.Equal(t, []string{restored}, b.covers(t))
	require.Equal(t, []string{uploaded}, a.covers(t))
	served = taskRequest139(b.profileTestApp, "GET", "/image/"+restored+"/128x128.webp", b.cookie, nil, nil)
	require.Equal(t, 200, served.Code, served.Body.String())
	require.Equal(t, "image/webp", served.Header().Get("Content-Type"))

	// Each orphan collection looks at its own folder and database only.
	orphan := uuid.New()
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 16, 16))))
	require.NoError(t, b.cache.SaveImageContext(t.Context(), orphan, &picture))
	require.Len(t, b.covers(t), 2)
	require.NoError(t, catalog.PruneOrphanedImages(t.Context(), b.store, b.cache))
	require.Equal(t, []string{restored}, b.covers(t))
	require.NoError(t, catalog.PruneOrphanedImages(t.Context(), a.store, a.cache))
	require.Equal(t, []string{uploaded}, a.covers(t))

	// Nothing reached the folder of the test configuration, which stands for a forgotten caller.
	require.Equal(t, before, shared.covers(t), fmt.Sprintf("a cover was written outside %s and %s", a.root, b.root))
}
