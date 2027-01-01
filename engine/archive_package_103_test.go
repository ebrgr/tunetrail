package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// Package round trips between a source and a disposable destination installation (ISSUE-103). The
// test processes share one image cache, so the source cover is deleted before loading the package.

func picture103(t *testing.T, c color.Color) uuid.UUID {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for x := range 32 {
		for y := range 32 {
			img.Set(x, y, c)
		}
	}
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, img))
	id := uuid.New()
	require.NoError(t, TestImageCache().SaveImageContext(t.Context(), id, &data))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(id) })
	return id
}

// package103 exports a source installation whose artist and album have uploaded covers.
func package103(t *testing.T) (data []byte, covers []uuid.UUID) {
	t.Helper()
	source := sourceApp103(t)
	covers = []uuid.UUID{picture103(t, color.RGBA{200, 0, 0, 255}), picture103(t, color.RGBA{0, 0, 200, 255})}
	require.NoError(t, source.store.Exec(`UPDATE artists SET image=?,image_source='User Upload' WHERE id=1`, covers[0].String()))
	require.NoError(t, source.store.Exec(`UPDATE releases SET image=?,image_source='User Upload' WHERE id=1`, covers[1].String()))
	w := source.request("GET", archivePath103+"export?images=1", "", "", true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "application/zip", w.Header().Get("Content-Type"))
	require.Equal(t, 400, source.request("GET", archivePath103+"export?images=1&version=2", "", "", true).Code)
	return w.Body.Bytes(), covers
}

func members103(t *testing.T, data []byte) (map[string][]byte, export.PackageManifest) {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	members := map[string][]byte{}
	for _, f := range reader.File {
		rc, err := f.Open()
		require.NoError(t, err)
		members[f.Name], err = io.ReadAll(rc)
		require.NoError(t, err)
		require.NoError(t, rc.Close())
	}
	var manifest export.PackageManifest
	require.NoError(t, json.Unmarshal(members[export.PackageManifestFile], &manifest))
	return members, manifest
}

// folder103 restores a package the supported way: from the profile's import folder on the server.
func folder103(t *testing.T, a *profileTestApp, data []byte, status int) {
	t.Helper()
	folderFor103(t, a, 1, data, status)
}

func folderFor103(t *testing.T, a *profileTestApp, profile int32, data []byte, status int) {
	t.Helper()
	dir := filepath.Join(cfg.ConfigDir(), "import", fmt.Sprint(profile))
	require.NoError(t, os.MkdirAll(dir, 0700))
	name := "tunetrail_" + uuid.NewString() + ".zip"
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0600))
	// Image packages remain supported by the boot folder importer, rather than the removed HTTP filename adapter.
	ctx := importer.WithFolderImport(db.WithProfile(t.Context(), profile))
	user, err := sessionUser160(a)
	require.NoError(t, err)
	if user.Role != models.UserRoleAdmin {
		ctx = importer.WithUntrustedImport(ctx)
	}
	_, err = importProfileFile(ctx, a.store, &mbz.MbzErrorCaller{}, TestImports(), fmt.Sprintf("%d/%s", profile, name))
	if status == 204 {
		require.NoError(t, err)
	} else {
		require.ErrorIs(t, err, importer.ErrInvalidFile)
	}

}

func zip103(t *testing.T, members map[string][]byte, extra ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	add := func(name string, data []byte) {
		method := zip.Deflate
		if strings.HasPrefix(name, "images/") {
			method = zip.Store
		}
		member, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		require.NoError(t, err)
		_, err = member.Write(data)
		require.NoError(t, err)
	}
	for name, data := range members {
		add(name, data)
	}
	for _, name := range extra {
		add(name, []byte("x"))
	}
	require.NoError(t, w.Close())
	return out.Bytes()
}

// imageIDs103 returns the cover identifiers of the only artist and album of a restored destination.
func imageIDs103(t *testing.T, app *profileTestApp) (ids []string) {
	t.Helper()
	for _, table := range []string{"artists", "releases"} {
		var id, source string
		require.NoError(t, app.store.QueryRow(`SELECT coalesce(image,''),coalesce(image_source,'') FROM `+table).Scan(&id, &source))
		ids = append(ids, id)
	}
	return ids
}

func exists103(id string) bool {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return false
	}
	_, err = os.Stat(TestImageCache().BuildImagePath(parsed, imagecache.ImageSizeSource))
	return err == nil
}

func TestPackageRoundTrip103(t *testing.T) {
	data, covers := package103(t)
	members, manifest := members103(t, data)
	require.Len(t, manifest.Images, 2)
	require.Len(t, members, 4)
	for _, entry := range manifest.Images {
		sum := sha256.Sum256(members[entry.File])
		require.Equal(t, entry.SHA256, hex.EncodeToString(sum[:]))
	}
	for _, id := range covers {
		require.NoError(t, TestImageCache().DeleteImage(id))
	}

	target := newProfileTestApp(t)
	folder103(t, target, data, 204)
	ids := imageIDs103(t, target)
	for _, id := range ids {
		require.True(t, exists103(id), "cover missing")
		t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(id)) })
	}
	listens := count103(t, target, `SELECT count(*) FROM listens`)
	require.Positive(t, listens)

	// Loading again adds nothing, and a missing cover is not invented.
	folder103(t, target, data, 204)
	require.Equal(t, ids, imageIDs103(t, target))
	require.Equal(t, listens, count103(t, target, `SELECT count(*) FROM listens`))

	// A cover chosen at the destination stays.
	local := picture103(t, color.RGBA{0, 200, 0, 255})
	require.NoError(t, target.store.Exec(`UPDATE artists SET image=?,image_source='User Upload'`, local.String()))
	before, err := os.ReadFile(TestImageCache().BuildImagePath(local, imagecache.ImageSizeSource))
	require.NoError(t, err)
	folder103(t, target, data, 204)
	require.Equal(t, local.String(), imageIDs103(t, target)[0])
	after, err := os.ReadFile(TestImageCache().BuildImagePath(local, imagecache.ImageSizeSource))
	require.NoError(t, err)
	require.Equal(t, before, after)

	// An administrator also fills an existing item that has no cover.
	require.NoError(t, target.store.Exec(`UPDATE releases SET image=NULL,image_source=NULL`))
	folder103(t, target, data, 204)
	filled := imageIDs103(t, target)[1]
	require.True(t, exists103(filled))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(filled)) })
}

// TestPackageOwnerImport103 lets a profile owner fill only the items the upload itself creates.
func TestPackageOwnerImport103(t *testing.T) {
	data, covers := package103(t)
	for _, id := range covers {
		require.NoError(t, TestImageCache().DeleteImage(id))
	}
	fresh := newProfileTestApp(t)
	cookie, owner := owner160(t, fresh)
	actor := &profileTestApp{store: fresh.store, router: fresh.router, cookie: cookie}
	folderFor103(t, actor, owner.ID, data, 204)
	for _, id := range imageIDs103(t, fresh) {
		require.True(t, exists103(id), "owner restore did not fill a new item's cover")
		t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(id)) })
	}

	// Items the owner's earlier import created are shared catalog by now: a later restore leaves them.
	shared := newProfileTestApp(t)
	history, _ := members103(t, data)
	cookie, owner = owner160(t, shared)
	actor = &profileTestApp{store: shared.store, router: shared.router, cookie: cookie}
	url := fmt.Sprintf("/admin/profile/%d/import", owner.ID)
	w := actor.adminUpload(t, "POST", url, map[string]string{"format": "tunetrail"}, "file", "history.json", history[export.PackageHistoryFile], true)
	require.Equal(t, 303, w.Code, w.Body.String())
	require.NoError(t, shared.store.Exec(`UPDATE releases SET image=NULL,image_source=NULL`))
	require.NoError(t, shared.store.Exec(`UPDATE artists SET image=NULL,image_source=NULL`))
	folderFor103(t, actor, owner.ID, data, 204)
	require.Equal(t, []string{"", ""}, imageIDs103(t, shared), "owner restore changed existing items")
}

// failingCovers103 fails the database write of a restored cover, as a busy database would.
type failingCovers103 struct{ *sqlite.Sqlite }

func (failingCovers103) FillArchiveImage(context.Context, string, int32, uuid.UUID, string) (bool, error) {
	return false, errors.New("database is locked")
}

// TestPackageResume103 keeps a package that failed for a reason other than its pictures, reports it so
// the cover search waits, and finishes it on the next start.
func TestPackageResume103(t *testing.T) {
	data, covers := package103(t)
	for _, id := range covers {
		require.NoError(t, TestImageCache().DeleteImage(id))
	}
	target := newProfileTestApp(t)
	folder := filepath.Join(cfg.ConfigDir(), "import", "1")
	require.NoError(t, os.MkdirAll(folder, 0700))
	name := "tunetrail_" + uuid.NewString() + ".zip"
	queued, done := filepath.Join(folder, name), filepath.Join(cfg.ConfigDir(), "import_complete", "1", name)
	require.NoError(t, os.WriteFile(queued, data, 0600))
	nop := zerolog.Nop()

	require.True(t, RunImporter(&nop, failingCovers103{target.store}, nil, TestImports()))
	require.FileExists(t, queued)
	require.NoFileExists(t, done)
	require.Positive(t, count103(t, target, `SELECT count(*) FROM listens`))

	require.False(t, RunImporter(&nop, target.store, nil, TestImports()))
	require.NoFileExists(t, queued)
	require.FileExists(t, done)
	for _, id := range imageIDs103(t, target) {
		require.True(t, exists103(id), "cover missing after resuming")
		t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(id)) })
	}

	// A package refused for its content stays too, but must not hold the cover search forever.
	require.NoError(t, os.WriteFile(queued, []byte("PK\x03\x04 truncated"), 0600))
	require.False(t, RunImporter(&nop, target.store, nil, TestImports()))
	require.NoError(t, os.Remove(queued))
}

// TestPackageRejected103 refuses altered packages before saving anything.
func TestPackageRejected103(t *testing.T) {
	data, _ := package103(t)
	members, manifest := members103(t, data)
	with := func(change func(map[string][]byte, *export.PackageManifest)) []byte {
		altered := map[string][]byte{}
		maps.Copy(altered, members)
		_, m := members103(t, data)
		change(altered, &m)
		encoded, err := json.Marshal(m)
		require.NoError(t, err)
		altered[export.PackageManifestFile] = encoded
		return zip103(t, altered)
	}
	file := manifest.Images[0].File
	history := func(files map[string][]byte, m *export.PackageManifest, content []byte) {
		sum := sha256.Sum256(content)
		files[export.PackageHistoryFile] = content
		m.History.Size, m.History.SHA256 = int64(len(content)), hex.EncodeToString(sum[:])
	}
	cases := map[string][]byte{
		"extra member":   zip103(t, members, "notes.txt"),
		"parent path":    zip103(t, members, "../escape"),
		"duplicate name": zip103(t, members, export.PackageHistoryFile),
		"unlisted image": zip103(t, members, "images/"+strings.Repeat("a", 64)+".webp"),
		"image bytes":    with(func(f map[string][]byte, _ *export.PackageManifest) { f[file] = []byte("changed") }),
		"image size":     with(func(_ map[string][]byte, m *export.PackageManifest) { m.Images[0].Size++ }),
		"history bytes": with(func(f map[string][]byte, _ *export.PackageManifest) {
			f[export.PackageHistoryFile] = append(f[export.PackageHistoryFile], ' ')
		}),
		"repeated owner":  with(func(_ map[string][]byte, m *export.PackageManifest) { m.Images = append(m.Images, m.Images[0]) }),
		"unknown version": with(func(_ map[string][]byte, m *export.PackageManifest) { m.Version = 2 }),
		"old history": with(func(f map[string][]byte, m *export.PackageManifest) {
			old := bytes.Replace(f[export.PackageHistoryFile], []byte(`"version": "4"`), []byte(`"version": "1"`), 1)
			require.NotEqual(t, f[export.PackageHistoryFile], old)
			history(f, m, old)
		}),
		"not a zip":           []byte("PK\x03\x04 truncated"),
		"compressed image":    recompress103(t, members),
		"overlapping entries": overlap103(t, data),
	}
	for name, altered := range cases {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, data, altered)
			target := newProfileTestApp(t)
			folder103(t, target, altered, 400)
			require.Zero(t, count103(t, target, `SELECT (SELECT count(*) FROM listens)+(SELECT count(*) FROM artists)`))
		})
	}

	// A member that is not an image is skipped; the history and the other cover still load.
	broken := with(func(f map[string][]byte, m *export.PackageManifest) {
		content := []byte("not an image")
		sum := sha256.Sum256(content)
		name := "images/" + hex.EncodeToString(sum[:]) + ".webp"
		delete(f, m.Images[0].File)
		f[name] = content
		m.Images[0].PackageFile = export.PackageFile{File: name, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
	})
	target := newProfileTestApp(t)
	folder103(t, target, broken, 204)
	require.Positive(t, count103(t, target, `SELECT count(*) FROM listens`))
	ids := imageIDs103(t, target)
	require.False(t, exists103(ids[0]))
	require.True(t, exists103(ids[1]))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(ids[1])) })
}

// recompress103 deflates every member, which a package never does to its images.
func recompress103(t *testing.T, members map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, data := range members {
		member, err := w.Create(name)
		require.NoError(t, err)
		_, err = member.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return out.Bytes()
}

// overlap103 makes each image claim more stored bytes than the whole file has, as entries sharing
// the same data would.
func overlap103(t *testing.T, data []byte) []byte {
	t.Helper()
	altered := bytes.Clone(data)
	changed := false
	// Central directory record: compressed size at 20, uncompressed at 24, name at 46.
	for i := 0; i+53 < len(altered); i++ {
		if string(altered[i:i+4]) == "PK\x01\x02" && string(altered[i+46:i+53]) == "images/" {
			size := uint32(len(altered))
			binary.LittleEndian.PutUint32(altered[i+20:], size)
			binary.LittleEndian.PutUint32(altered[i+24:], size)
			changed = true
		}
	}
	require.True(t, changed)
	return altered
}

// TestPackageUploadRefused103 keeps the screen and the upload API to JSON histories.
func TestPackageUploadRefused103(t *testing.T) {
	data, _ := package103(t)
	target := newProfileTestApp(t)
	for _, format := range []string{"tunetrail", "koito"} {
		w := target.adminUpload(t, "POST", "/admin/profile/1/import", map[string]string{"format": format}, "file", "images.zip", data, true)
		require.Equal(t, 400, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "import folder")
	}
	path := filepath.Join(t.TempDir(), "images.zip")
	require.NoError(t, os.WriteFile(path, data, 0600))
	ctx := db.WithProfile(t.Context(), 1)
	_, err := TestImports().Upload(ctx, target.store, nil, 1, "tunetrail", path)
	require.ErrorIs(t, err, importer.ErrPackageUpload)
	require.Zero(t, count103(t, target, `SELECT count(*) FROM listens`))

	// The history sent first and the package placed on the server later still brings the covers.
	history, _ := members103(t, data)
	import103(t, target, history[export.PackageHistoryFile], 303)
	require.NoError(t, target.store.Exec(`UPDATE releases SET image=NULL,image_source=NULL`))
	folder103(t, target, data, 204)
	id := imageIDs103(t, target)[1]
	require.True(t, exists103(id))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(id)) })
}

// TestPackageStartupImport103 restores the file the server finds when it starts.
func TestPackageStartupImport103(t *testing.T) {
	data, covers := package103(t)
	for _, id := range covers {
		require.NoError(t, TestImageCache().DeleteImage(id))
	}
	target := newProfileTestApp(t)
	folder := filepath.Join(cfg.ConfigDir(), "import", "1")
	require.NoError(t, os.MkdirAll(folder, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "tunetrail_images.zip"), data, 0600))
	nop := zerolog.Nop()
	RunImporter(&nop, target.store, nil, TestImports())
	for _, id := range imageIDs103(t, target) {
		require.True(t, exists103(id), "cover missing")
		t.Cleanup(func() { _ = TestImageCache().DeleteImage(uuid.MustParse(id)) })
	}

	refused := target.request("GET", archivePath103+"export?images=1&version=2", "", "", true)
	require.Empty(t, refused.Header().Get("Content-Disposition"))
}
