package webui

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
)

// The pages look for the capabilities below, db.AwardsStore, db.FeedbackStore and
// db.RecordingFeedbackReader at runtime. ReadStore leaves them out so that a page can be read
// from a partial store, as the page tests do; the section that needs a missing one is omitted
// or reported as failed. The production store must have all of them, and the engine checks
// that at build time (#106).

// ExtrasStore reads the dated genre and artist rows of the genre flow and the phases.
type ExtrasStore interface {
	RewindGenreListens(context.Context, db.Timeframe) (*db.GenreListens, error)
	RewindArtistListens(context.Context, db.Timeframe) ([]db.ArtistListen, error)
}

// MetadataChartsStore reads the genre, decade and country charts.
type MetadataChartsStore interface {
	MetadataCharts(context.Context, db.Timeframe) ([]db.MetadataChartRow, error)
}

// RankPositionStore reads the previous positions that annotate a ranking.
type RankPositionStore interface {
	RankPositions(context.Context, string, db.GetItemsOpts, []int32) (db.RankPositions, error)
}

// ReadReuser lets the reads of one page share results while the history is unchanged.
type ReadReuser interface {
	ReuseReads(context.Context) context.Context
}

// DescriptiveValueStore reads the genres, tags and dates of one item.
type DescriptiveValueStore interface {
	DescriptiveValues(context.Context, string, int32) ([]db.DescriptiveValue, error)
}

// ClientDistributionStore counts the listens of each declared client.
type ClientDistributionStore interface {
	ClientDistribution(context.Context, db.Timeframe) ([]db.ClientCount, error)
}
