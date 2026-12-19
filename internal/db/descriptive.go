package db

import "github.com/ebrgr/tunetrail/internal/models"

// DescriptiveValue retains the source needed to attribute displayed metadata.
type DescriptiveValue struct {
	Kind, Value, Source string
}

// MetadataChartRow is one distinct category weighted by listen count.
type MetadataChartRow struct {
	Chart, Value   string
	Count, Covered int64
	Album          *models.Album
}

// ClientCount is one declared listening client weighted by final listen count.
type ClientCount struct {
	Client string
	Count  int64
}

// GenreListen is the share of the dated listens at one instant that went to one genre
// (ISSUE-367): each listen is split evenly over the preferred genres of its track.
type GenreListen struct {
	ListenedAt int64
	Genre      string
	Weight     float64
}

// GenreListens holds the weighted genre rows of a period and its dated listen total,
// so callers can measure the genre coverage of the same listens.
type GenreListens struct {
	Rows  []GenreListen
	Total int64
}

// ArtistListen counts the listens credited to one artist name at one instant (ISSUE-367).
type ArtistListen struct {
	ListenedAt int64
	Artist     string
	Count      int64
}
