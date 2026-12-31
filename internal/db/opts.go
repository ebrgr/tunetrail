package db

import (
	"time"

	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type GetAlbumOpts struct {
	ID                 int32
	MusicBrainzID      uuid.UUID
	ArtistID           int32
	ArtistIDs          []int32 // Match aliases for any of these credits, using Titles.
	WithoutReleaseMBID bool    // Limit the alias lookup to albums without a release MBID.
	Title              string
	Titles             []string
	Image              uuid.UUID
}

type GetArtistOpts struct {
	ID            int32
	MusicBrainzID uuid.UUID
	Name          string
	Image         uuid.UUID
}

type GetTrackOpts struct {
	AllowUnplayed bool // Used only for this profile's playing-now metadata.
	ID            int32
	MusicBrainzID uuid.UUID
	Title         string
	ReleaseID     int32
	ArtistIDs     []int32
}

type SaveTrackOpts struct {
	Title          string
	AlbumID        int32
	ArtistIDs      []int32
	RecordingMbzID uuid.UUID
	Duration       int32
	// OnlyIfAbsent repeats the caller's lookup under the write lock and returns ErrCatalogChanged on a match (#102).
	OnlyIfAbsent bool
}

type SaveAlbumOpts struct {
	Title          string
	MusicBrainzID  uuid.UUID
	Type           string
	ArtistIDs      []int32
	VariousArtists bool
	Image          uuid.UUID
	ImageSrc       string
	Aliases        []string
	// OnlyIfAbsent holds the lookup that found no album. The save repeats it under the write lock
	// and returns ErrCatalogChanged on a match (#102). Only ArtistIDs, Titles and WithoutReleaseMBID apply.
	OnlyIfAbsent *GetAlbumOpts
}

type SaveArtistOpts struct {
	Name          string
	MusicBrainzID uuid.UUID
	Aliases       []string
	Image         uuid.UUID
	ImageSrc      string
	// OnlyIfAbsent repeats the caller's lookup under the write lock and returns ErrCatalogChanged on a match (#102).
	OnlyIfAbsent bool
}

type SaveUserOpts struct {
	Username string
	Password string
	Role     models.UserRole
}

type SaveApiKeyOpts struct {
	Key       string
	UserID    int32
	ProfileID int32
	Label     string
}

type SaveListenOpts struct {
	TrackID   int32
	Time      time.Time
	UserID    int32
	ProfileID int32
	Client    string
}

type UpdateTrackOpts struct {
	ID            int32
	MusicBrainzID uuid.UUID
	Duration      int32
	AddArtists    []int32
	RemoveArtists []int32

	// OnlyFillMusicBrainzID prevents ingestion from replacing an existing identity.
	OnlyFillMusicBrainzID bool
}

type UpdateArtistOpts struct {
	ID            int32
	MusicBrainzID uuid.UUID
	Image         uuid.UUID
	ImageSrc      string
}

type UpdateAlbumOpts struct {
	ID                   int32
	MusicBrainzID        uuid.UUID
	Image                uuid.UUID
	ImageSrc             string
	VariousArtistsUpdate bool
	VariousArtistsValue  bool
}

type UpdateUserOpts struct {
	ID       int32
	Username string
	Password string
}

type AddArtistsToAlbumOpts struct {
	// Derived indicates artists supplied by track ingestion rather than independent album credits.
	Derived   bool
	AlbumID   int32
	ArtistIDs []int32
}

type AddArtistsToTrackOpts struct {
	TrackID   int32
	ArtistIDs []int32
}

const (
	TrackByRecording = "recording"
	TrackByRelease   = "release"
)

type GetItemsOpts struct {
	// Offset supports bounded API pagination without changing page-based web callers.
	Offset    *int
	Limit     int
	Page      int
	Timeframe Timeframe

	// TrackGrouping defaults to recording when unset.
	TrackGrouping string

	// Used only for getting top tracks
	ArtistID int
	AlbumID  int

	// Used for getting listens
	TrackID int
	EventID string
}

type ListenActivityOpts struct {
	// Timeframe optionally bounds streaks to the selected dashboard interval.
	Timeframe *Timeframe
	Step      StepInterval
	Range     int
	Month     int
	Year      int
	Timezone  *time.Location
	AlbumID   int32
	ArtistID  int32
	TrackID   int32
	// Now freezes the clock shared by activity queries and presentation when set.
	Now time.Time
}

type TimeListenedOpts struct {
	Timeframe Timeframe
	AlbumID   int32
	ArtistID  int32
	TrackID   int32
}

type GetExportPageOpts struct {
	ProfileID       int32
	AfterEventID    string
	ThroughSequence int64
	Limit           int32
}

type GetInterestOpts struct {
	Buckets  int
	AlbumID  int32
	ArtistID int32
	TrackID  int32
}

// BootstrapAdminOpts supplies the configured first account and its initial machine key.
type BootstrapAdminOpts struct{ Username, Password, APIKey string }
