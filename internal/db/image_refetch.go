package db

import (
	"context"

	"github.com/google/uuid"
)

// ImageRecord is the stored cover of one artist or album (ISSUE-308). Image keeps the column
// text, so a conditional replacement can compare it exactly; both fields are empty for NULL.
type ImageRecord struct {
	Image  string
	Source string
}

// ImageItem is one artist or album of the catalog and its stored cover (#18). Image is empty when
// there is none.
type ImageItem struct {
	ID    int32
	Name  string
	Image string
	// Source is the web address, the upload marker, or empty for an unknown origin.
	Source string
}

// ImageRefetchStore serves the administrative missing-image list and the per-item lookup. The
// kind is "artist" or "album".
type ImageRefetchStore interface {
	ImageRecord(ctx context.Context, kind string, id int32) (ImageRecord, error)
	// ImageItems lists every named item of the kind by ID. Whether a stored cover can be shown
	// depends on files, so the caller filters the list.
	ImageItems(ctx context.Context, kind string) ([]ImageItem, error)
	// ReplaceFetchedImage stores a looked-up image only while the item still holds old and that
	// cover is replaceable: none, or one with a web address. It reports whether it wrote.
	ReplaceFetchedImage(ctx context.Context, kind string, id int32, old string, image uuid.UUID, source string) (bool, error)
}
