package db

import (
	"encoding/json"
	"time"

	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type InformationSource string

const (
	InformationSourceInferred     InformationSource = "Inferred"
	InformationSourceMusicBrainz  InformationSource = "MusicBrainz"
	InformationSourceUserProvided InformationSource = "User"
)

type ListenActivityItem struct {
	Start   time.Time `json:"start_time"`
	Listens int64     `json:"listens"`
}

type PaginatedResponse[T any] struct {
	Items        []T   `json:"items"`
	TotalCount   int64 `json:"total_record_count"`
	ItemsPerPage int32 `json:"items_per_page"`
	HasNextPage  bool  `json:"has_next_page"`
	CurrentPage  int32 `json:"current_page"`
}

type RankedItem[T any] struct {
	Item T     `json:"item"`
	Rank int64 `json:"rank"`
}

// ArchiveImage is the cover association of one exported artist or album.
type ArchiveImage struct {
	Image  uuid.UUID
	Source string
}

// ArchiveImageTarget is the local item a package cover belongs to.
type ArchiveImageTarget struct {
	ID     int32
	Image  *uuid.UUID
	Source string
}

type ExportItem struct {
	ThroughSequence    int64
	Cursor             string
	EventID            string
	EventNamespace     string
	CatalogNamespace   string
	RecordingID        int64
	TrackReference     string
	DiscNumber         int
	TrackNumber        int
	MBIDSource         string
	MBIDDeclaredAt     string
	Origin             string
	Provenance         json.RawMessage
	ListenedAt         time.Time
	UserID             int32
	Client             *string
	TrackID            int32
	TrackMbid          *uuid.UUID
	DurationPlayed     *int64
	TrackDuration      int32
	TrackAliases       []models.Alias
	ReleaseID          int32
	ReleaseMbid        *uuid.UUID
	ReleaseImage       *uuid.UUID
	ReleaseImageSource string
	VariousArtists     bool
	ReleaseAliases     []models.Alias
	ReleaseArtists     []models.ArtistWithFullAliases
	Artists            []models.ArtistWithFullAliases

	RecordingDeclarations []models.MBIDDeclaration
	// Descriptive values of the occurrence and its release; artist values stay on Artists (ISSUE-103).
	TrackMetadata   []models.DescriptiveObservation
	ReleaseMetadata []models.DescriptiveObservation
}

type InterestBucket struct {
	BucketStart time.Time `json:"bucket_start"`
	// Exclusive, except for the final bucket, whose end is inclusive.
	BucketEnd   time.Time `json:"bucket_end"`
	ListenCount int64     `json:"listen_count"`
}
