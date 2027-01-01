package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

// This file restores TuneTrail packages: a versioned archive history with its artist and album covers. The
// uploaded zip is untrusted; it is checked whole before anything is saved (ISSUE-103).

// maxPackageManifestBytes bounds the manifest; the image count is shared with the exporter.
const maxPackageManifestBytes = 32 << 20

// packageBusyWait is the pause before retrying a cover while the image pipeline is full.
const packageBusyWait = 200 * time.Millisecond

var packageImageName = regexp.MustCompile(`^images/([0-9a-f]{64})\.webp$`)

type PackageImageStore interface {
	ArchiveImageTarget(ctx context.Context, profile int32, namespace, kind string, source int32, localIDs bool) (db.ArchiveImageTarget, bool, error)
	FillArchiveImage(ctx context.Context, kind string, id int32, image uuid.UUID, source string) (bool, error)
}

// isZip recognizes a package by its content, whatever the file is called.
func isZip(file *os.File) (bool, error) {
	magic := make([]byte, 4)
	if _, err := file.ReadAt(magic, 0); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	return string(magic) == "PK\x03\x04", nil
}

// packageContent is a validated package: its members by name and its manifest.
type packageContent struct {
	members  map[string]*zip.File
	manifest export.PackageManifest
}

// openPackage checks member names, counts, sizes and the manifest before any content is used.
func openPackage(file *os.File) (*packageContent, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(file, info.Size())
	if err != nil {
		return nil, invalidFile(err)
	}
	if len(reader.File) > export.MaxPackageImages+2 {
		return nil, invalidFile(fmt.Errorf("too many package members"))
	}
	content := &packageContent{members: map[string]*zip.File{}}
	// A package has no size limit. Images are stored uncompressed and together cannot exceed the
	// file, so a small zip cannot expand into more image data than it holds.
	var images uint64
	for _, member := range reader.File {
		var limit uint64
		switch {
		case member.Name == export.PackageManifestFile:
			limit = maxPackageManifestBytes
		case member.Name == export.PackageHistoryFile:
			limit = uint64(MaxKoitoJSONBytes)
		case packageImageName.MatchString(member.Name):
			limit = imagepipeline.MaxBytes
			if member.Method != zip.Store || member.CompressedSize64 != member.UncompressedSize64 {
				return nil, invalidFile(fmt.Errorf("package images must be stored uncompressed"))
			}
			images += min(member.CompressedSize64, uint64(info.Size())+1) //nolint:gosec // a file size is never negative
		default:
			return nil, invalidFile(fmt.Errorf("unexpected package member"))
		}
		if content.members[member.Name] != nil || !member.Mode().IsRegular() || member.UncompressedSize64 > limit || images > uint64(info.Size()) { //nolint:gosec // a file size is never negative
			return nil, invalidFile(fmt.Errorf("invalid package member"))
		}
		content.members[member.Name] = member
	}
	raw, err := readMember(content.members[export.PackageManifestFile], maxPackageManifestBytes)
	if err != nil {
		return nil, err
	}
	m := &content.manifest
	if err := json.Unmarshal(raw, m); err != nil || m.Format != export.PackageFormat || m.Version != export.PackageVersion ||
		m.History.File != export.PackageHistoryFile || content.members[export.PackageHistoryFile] == nil {
		return nil, invalidFile(fmt.Errorf("invalid package manifest"))
	}
	if len(m.Images) > export.MaxPackageImages {
		return nil, invalidFile(fmt.Errorf("too many package images"))
	}
	listed := map[string]bool{export.PackageManifestFile: true, export.PackageHistoryFile: true}
	owners := map[string]bool{}
	for _, image := range m.Images {
		match := packageImageName.FindStringSubmatch(image.File)
		owner := fmt.Sprintf("%s:%d", image.Kind, image.ID)
		if match == nil || match[1] != image.SHA256 || content.members[image.File] == nil || owners[owner] || image.ID <= 0 ||
			(image.Kind != export.PackageArtist && image.Kind != export.PackageAlbum) {
			return nil, invalidFile(fmt.Errorf("invalid package image"))
		}
		owners[owner], listed[image.File] = true, true
	}
	if len(listed) != len(content.members) {
		return nil, invalidFile(fmt.Errorf("package members differ from the manifest"))
	}
	return content, nil
}

// readMember reads one member within a limit, whatever size its header declares.
func readMember(member *zip.File, limit int64) ([]byte, error) {
	if member == nil {
		return nil, invalidFile(fmt.Errorf("package member missing"))
	}
	reader, err := member.Open()
	if err != nil {
		return nil, invalidFile(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, invalidFile(fmt.Errorf("unreadable package member"))
	}
	return data, nil
}

// verify hashes every member and leaves the history in a private temporary file.
func (c *packageContent) verify(ctx context.Context) (history *os.File, err error) {
	// Each member is inflated once, however many items share it.
	sizes := map[string]int64{}
	for _, image := range c.manifest.Images {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		size, seen := sizes[image.File]
		if !seen {
			data, err := readMember(c.members[image.File], imagepipeline.MaxBytes)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) != image.SHA256 {
				return nil, invalidFile(fmt.Errorf("package image differs from the manifest"))
			}
			size = int64(len(data))
			sizes[image.File] = size
		}
		if size != image.Size {
			return nil, invalidFile(fmt.Errorf("package image differs from the manifest"))
		}
	}
	dir := path.Join(cfg.ConfigDir(), "import_staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	temporary, err := os.CreateTemp(dir, "package-*")
	if err != nil {
		return nil, err
	}
	// A local name: the error returns below reset the named result before this runs.
	defer func() {
		if err != nil {
			temporary.Close()
			os.Remove(temporary.Name()) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
		}
	}()
	reader, err := c.members[export.PackageHistoryFile].Open()
	if err != nil {
		return nil, invalidFile(err)
	}
	defer reader.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(temporary, hash), io.LimitReader(&contextReader{ctx: ctx, reader: reader}, MaxKoitoJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("extract package history: %w", err)
	}
	if size > MaxKoitoJSONBytes || size != c.manifest.History.Size || hex.EncodeToString(hash.Sum(nil)) != c.manifest.History.SHA256 {
		return nil, invalidFile(fmt.Errorf("package history differs from the manifest"))
	}
	if _, err = temporary.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return temporary, nil
}

// packageCitations maps each artist and album the history names to its catalog namespace.
type packageCitations map[string]map[int32]string

func (c packageCitations) add(item *db.ExportItem) {
	cite := func(kind string, id int32) {
		if _, ok := c[kind][id]; !ok && id > 0 {
			c[kind][id] = item.CatalogNamespace
		}
	}
	cite(export.PackageAlbum, item.ReleaseID)
	for _, artist := range item.Artists {
		cite(export.PackageArtist, artist.ID)
	}
	for _, artist := range item.ReleaseArtists {
		cite(export.PackageArtist, artist.ID)
	}
}

// ErrPackageIncomplete marks a package that failed for a reason other than its content, so loading it
// again can finish it. The startup cover search waits while one is pending (ISSUE-103).
var ErrPackageIncomplete = errors.New("package restore is incomplete")

func incomplete(err error) error {
	if errors.Is(err, ErrInvalidFile) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrPackageIncomplete, err)
}

// unusableImage reports a member the image pipeline refuses for what it is. Any other failure, such as
// a database or disk error, is not the picture's fault.
func unusableImage(err error) bool {
	return slices.ContainsFunc([]error{imagepipeline.ErrInvalidImage, imagepipeline.ErrFormat,
		imagepipeline.ErrDimensions, imagepipeline.ErrTooLarge, imagepipeline.ErrAnimation},
		func(target error) bool { return errors.Is(err, target) })
}

// packageRestores counts the package imports in progress.
var packageRestores atomic.Int32

// PackageRestoreActive reports that a package import may still bring original covers, so automatic
// lookups should not get there first (ISSUE-307).
func PackageRestoreActive() bool { return packageRestores.Load() > 0 }

// importPackage restores the history first, then the covers of the items it cites.
func (im *Importer) importPackage(ctx context.Context, store importStore, profileID int32, file *os.File) (int, int, error) {
	packageRestores.Add(1)
	defer packageRestores.Add(-1)
	content, err := openPackage(file)
	if err != nil {
		return 0, 0, err
	}
	history, err := content.verify(ctx)
	if err != nil {
		return 0, 0, incomplete(err)
	}
	defer os.Remove(history.Name())
	defer history.Close()

	var underlying any = store
	if counting, ok := store.(countingStore); ok {
		underlying = counting.UploadStore
	}
	images, ok := underlying.(PackageImageStore)
	if !ok {
		return 0, 0, fmt.Errorf("package restore is unavailable")
	}
	created := db.CreatedMedia{}
	cited := packageCitations{export.PackageArtist: {}, export.PackageAlbum: {}}
	ctx = db.WithCreatedMedia(ctx, created)
	_, saved, present, err := restoreKoitoHistory(ctx, store, profileID, history, cited.add)
	if err != nil {
		return 0, 0, incomplete(err)
	}
	// Items sharing one cover are handled together, so the member is read once.
	entries := slices.Clone(content.manifest.Images)
	slices.SortStableFunc(entries, func(a, b export.PackageImage) int { return strings.Compare(a.File, b.File) })
	restored, kept, rejected := 0, 0, 0
	var loaded string
	var data []byte
	for _, image := range entries {
		namespace, ok := cited[image.Kind][image.ID]
		if !ok {
			continue
		}
		if image.File != loaded {
			if data, err = readMember(content.members[image.File], imagepipeline.MaxBytes); err != nil {
				// The member passed verification, so reading it again failed for another reason.
				return saved, present, fmt.Errorf("%w: %w", ErrPackageIncomplete, err)
			}
			loaded = image.File
		}
		done, err := restoreImage(ctx, images, im.Images, profileID, namespace, image, data, created)
		// The history is already saved: wait for the shared image pipeline instead of giving up.
		for errors.Is(err, imagepipeline.ErrBusy) && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(packageBusyWait):
				done, err = restoreImage(ctx, images, im.Images, profileID, namespace, image, data, created)
			}
		}
		switch {
		case ctx.Err() != nil:
			return saved, present, incomplete(ctx.Err())
		case err == nil && done:
			restored++
		case err == nil:
			kept++
		case unusableImage(err):
			// A member that is not a usable image does not undo the others.
			rejected++
		default:
			// Stop here: what is already saved is kept and loading the package again fills the rest.
			return saved, present, incomplete(fmt.Errorf("restore package image: %w", err))
		}
	}
	logger.FromContext(ctx).Info().Int("restored", restored).Int("kept_local", kept).Int("rejected", rejected).Msg("Package covers restored")
	return saved, present, nil
}

// restoreImage fills a cover the destination is missing; it never replaces a local file. Covers are
// shared between profiles, so a profile owner reaches only items this import created. An
// administrator also fills items without a cover, or still waiting for their first download.
// The file is written to cache, the one the server reads covers from (#158).
func restoreImage(ctx context.Context, store PackageImageStore, cache *imagecache.Cache, profileID int32, namespace string, image export.PackageImage, data []byte, created db.CreatedMedia) (bool, error) {
	trusted := db.ImportedCatalogProfile(ctx) == 0
	target, found, err := store.ArchiveImageTarget(ctx, profileID, namespace, image.Kind, image.ID, trusted)
	if err != nil || !found {
		return false, err
	}
	if !trusted && !created[db.MediaRef{Kind: image.Kind, ID: target.ID}] {
		return false, nil
	}
	// The gate keeps the orphan collector away until the file has its association, and makes the
	// look at the local file and the write one step.
	unlock, err := cache.LockPublicationContext(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	id := uuid.New()
	if target.Image != nil {
		pending := created[db.MediaRef{Kind: image.Kind, ID: target.ID}] || imagefetch.IsPublicSource(target.Source)
		if _, err := os.Stat(cache.BuildImagePath(*target.Image, imagecache.ImageSizeSource)); !pending || !errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		id = *target.Image
	}
	if err := cache.SaveImageContext(ctx, id, bytes.NewReader(data)); err != nil {
		return false, err
	}
	if target.Image != nil {
		return true, nil
	}
	filled, err := store.FillArchiveImage(ctx, image.Kind, target.ID, id, catalog.ImageSourceUserUpload)
	if err != nil || !filled {
		return false, errors.Join(err, cache.DeleteImage(id))
	}
	return true, nil
}
