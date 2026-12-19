package webui

import (
	"github.com/ebrgr/tunetrail/internal/db"
	"time"
)

type MediaMetadataValue struct {
	db.DescriptiveValue
	Flag string
}

// MediaPage contains public catalog metadata and statistics of the resolved profile.
type MediaPage struct {
	Item
	Kind, Type, MusicBrainzURL    string
	Accent                        string
	TimeListened, MinutesListened int64
	FirstListen                   *time.Time
	Album                         *Link
	TopTracks                     Card
	Albums                        []Item
	AlbumsURL, HistoryURL         string
	AlbumsMore                    bool
	Interest                      *InterestGraph
	Metadata                      []MediaMetadataValue
	MetadataMusicBrainz           bool
	MetadataEditURL               string
}

// mediaAction carries the approved destination and its rendering metadata.
type mediaAction struct {
	URL, Label, Fallback, Icon string
	Artwork                    bool
}
