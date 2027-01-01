package export

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"slices"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
)

// A package is a zip holding the current archive history, the covers of its artists and albums, and a
// manifest written last that gives the size and SHA-256 of every other member (ISSUE-103).
const (
	PackageFormat       = "tunetrail-package"
	PackageVersion      = 1
	PackageManifestFile = "manifest.json"
	PackageHistoryFile  = "tunetrail.json"

	// Kinds of the catalog items a package image belongs to.
	PackageArtist = "artist"
	PackageAlbum  = "album"
)

// MaxPackageImages keeps the manifest within what the restore reads. A package has no size limit.
const MaxPackageImages = 150000

// packageBusyWait is the pause before retrying a download while the image pipeline is full.
const packageBusyWait = 200 * time.Millisecond

type PackageManifest struct {
	Format  string         `json:"format"`
	Version int            `json:"version"`
	History PackageFile    `json:"history"`
	Images  []PackageImage `json:"images"`
}

type PackageFile struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// PackageImage links one member to an artist or album by the identifier the history uses for it.
type PackageImage struct {
	Kind string `json:"kind"`
	ID   int32  `json:"id"`
	PackageFile
}

// packageRecorder notes which artists and albums the exported history cites.
type packageRecorder struct {
	db.ExportStore
	cited map[string]map[int32]bool
}

func (r packageRecorder) GetExportPage(ctx context.Context, opts db.GetExportPageOpts) ([]*db.ExportItem, error) {
	items, err := r.ExportStore.GetExportPage(ctx, opts)
	for _, item := range items {
		r.add(PackageAlbum, item.ReleaseID)
		for _, artists := range [][]models.ArtistWithFullAliases{item.Artists, item.ReleaseArtists} {
			for _, artist := range artists {
				r.add(PackageArtist, artist.ID)
			}
		}
	}
	return items, err
}

func (r packageRecorder) add(kind string, id int32) {
	if id > 0 {
		r.cited[kind][id] = true
	}
}

// digest counts and hashes what is written to one member.
type digest struct {
	io.Writer
	hash hash.Hash
	size int64
}

func newDigest(w io.Writer) *digest { return &digest{Writer: w, hash: sha256.New()} }

func (d *digest) Write(p []byte) (int, error) {
	n, err := d.Writer.Write(p)
	d.hash.Write(p[:n])
	d.size += int64(n)
	return n, err
}

func (d *digest) file(name string) PackageFile {
	return PackageFile{File: name, Size: d.size, SHA256: hex.EncodeToString(d.hash.Sum(nil))}
}

// ExportPackage streams the package. The zip directory is written only on success, so an
// interrupted download is not a readable zip. The covers are read from cache (#158).
func ExportPackage(ctx context.Context, profile *models.ListeningProfile, store db.ExportStore, cache *imagecache.Cache, out io.Writer) error {
	archive := zip.NewWriter(checkedWriter{out})
	recorder := packageRecorder{ExportStore: store, cited: map[string]map[int32]bool{PackageArtist: {}, PackageAlbum: {}}}
	member, err := archive.Create(PackageHistoryFile)
	if err != nil {
		return fmt.Errorf("export package: %w", err)
	}
	history := newDigest(member)
	if err := ExportData(ctx, profile, recorder, history); err != nil {
		return err
	}
	manifest := PackageManifest{Format: PackageFormat, Version: PackageVersion, History: history.file(PackageHistoryFile), Images: []PackageImage{}}
	if err := writePackageImages(ctx, archive, store, cache, recorder.cited, &manifest); err != nil {
		return err
	}
	member, err = archive.Create(PackageManifestFile)
	if err != nil {
		return fmt.Errorf("export package: %w", err)
	}
	if err := json.NewEncoder(member).Encode(manifest); err != nil {
		return fmt.Errorf("export package: %w", err)
	}
	if err := archive.Close(); err != nil {
		return fmt.Errorf("export package: %w", err)
	}
	return nil
}

// writePackageImages adds each cited cover once, even when several items share its bytes. A cover
// that cannot be obtained is left out; the history still carries its public address, if any.
func writePackageImages(ctx context.Context, archive *zip.Writer, store db.ExportStore, cache *imagecache.Cache, cited map[string]map[int32]bool, manifest *PackageManifest) error {
	written := map[string]bool{}
	missing, over := 0, 0
	for _, kind := range []string{PackageArtist, PackageAlbum} {
		ids := make([]int32, 0, len(cited[kind]))
		for id := range cited[kind] {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		images, err := store.ArchiveImages(ctx, kind, ids)
		if err != nil {
			return fmt.Errorf("export package images: %w", err)
		}
		for _, id := range ids {
			image, ok := images[id]
			if !ok {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			path := cache.BuildImagePath(image.Image, imagecache.ImageSizeSource)
			data, err := os.ReadFile(path) //nolint:gosec // BuildImagePath uses only a UUID inside the image cache
			if os.IsNotExist(err) && image.Source != "" {
				// Covers are fetched on first view, so some may not be on disk yet.
				if err = downloadCover(ctx, cache, image); err == nil {
					data, err = os.ReadFile(path) //nolint:gosec // BuildImagePath uses only a UUID inside the image cache
				}
			}
			if err != nil || len(data) == 0 || len(data) > imagepipeline.MaxBytes {
				missing++
				continue
			}
			sum := sha256.Sum256(data)
			file := PackageFile{File: "images/" + hex.EncodeToString(sum[:]) + ".webp", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
			if len(manifest.Images) >= MaxPackageImages {
				over++
				continue
			}
			if !written[file.File] {
				// WebP is already compressed.
				member, err := archive.CreateHeader(&zip.FileHeader{Name: file.File, Method: zip.Store})
				if err != nil {
					return fmt.Errorf("export package: %w", err)
				}
				if _, err := member.Write(data); err != nil {
					return fmt.Errorf("export package: %w", err)
				}
				written[file.File] = true
			}
			manifest.Images = append(manifest.Images, PackageImage{Kind: kind, ID: id, PackageFile: file})
		}
	}
	if missing > 0 || over > 0 {
		logger.FromContext(ctx).Warn().Int("missing", missing).Int("over_limit", over).Msg("Export package: some covers were left out")
	}
	return nil
}

// downloadCover fetches one cover, waiting for the shared image pipeline. Each request has its own
// timeout, and the export stops when the person cancels the download.
func downloadCover(ctx context.Context, cache *imagecache.Cache, image db.ArchiveImage) error {
	for {
		err := cache.DownloadRecordedImage(ctx, image.Image, image.Source)
		if !errors.Is(err, imagepipeline.ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(packageBusyWait):
		}
	}
}
