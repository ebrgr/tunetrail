package importer

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// importStore is the minimal interface required by all importer functions.
type Store interface {
	AdmitOccurrence(context.Context, ingest.Batch) ([]ingest.Result, error)
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
	db.ListenStore
}

// importStore preserves the existing parser signatures.
type importStore = Store
