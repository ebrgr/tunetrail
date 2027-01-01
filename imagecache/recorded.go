package imagecache

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

// FileState tells whether the image recorded for an item can be shown from this server (#18).
type FileState int

const (
	// FilePresent means the source file is stored, or its state could not be read.
	FilePresent FileState = iota
	// FileMissing means there is no source file; its address, if any, may still work.
	FileMissing
	// AddressGone means there is no source file and its address last answered that it has no image.
	AddressGone
)

// gonePath is the marker of a dead address. It sits in the image's own folder, so it survives a
// restart without a schema change and the orphan collector removes it with the image.
func (c *Cache) gonePath(id uuid.UUID) string {
	return filepath.Join(filepath.Dir(c.BuildImagePath(id, ImageSizeSource)), "source-gone")
}

// DownloadRecordedImage downloads the image that an item records under id, and remembers when the
// address answers that the image no longer exists. A temporary failure records nothing. The marker
// never stops a later attempt, so an address that comes back heals by itself.
func (c *Cache) DownloadRecordedImage(ctx context.Context, id uuid.UUID, url string) error {
	err := c.DownloadImageContext(ctx, id, url)
	if errors.Is(err, imagefetch.ErrGone) {
		c.MarkAddressGone(ctx, id)
	}
	return err
}

// MarkAddressGone records that the address of a recorded image is dead. Failing to write the marker
// only leaves the image reported as a missing file.
func (c *Cache) MarkAddressGone(ctx context.Context, id uuid.UUID) {
	err := os.MkdirAll(filepath.Dir(c.gonePath(id)), 0700)
	if err == nil {
		err = os.WriteFile(c.gonePath(id), nil, 0600)
	}
	if err != nil {
		logger.FromContext(ctx).Warn().Err(err).Msg("Failed to record a dead image address")
	}
}

// RecordedFileState reads the local state of one image. It only looks at files and never contacts
// the address. The source file wins over a marker left behind.
func (c *Cache) RecordedFileState(id uuid.UUID) FileState {
	if _, err := os.Stat(c.BuildImagePath(id, ImageSizeSource)); !errors.Is(err, fs.ErrNotExist) {
		return FilePresent
	}
	if _, err := os.Stat(c.gonePath(id)); err == nil {
		return AddressGone
	}
	return FileMissing
}
