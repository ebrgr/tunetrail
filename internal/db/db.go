// package db defines the database interface
package db

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// SearchLimit bounds the artists and the albums listed by the search page and the merge screens.
const SearchLimit = 50

type ArtistStore interface {
	// KnownFeaturedArtists returns the exact text credits visible to the destination.
	KnownFeaturedArtists(ctx context.Context, names []string) (map[string]bool, error)
	GetArtist(ctx context.Context, opts GetArtistOpts) (*models.Artist, error)
	GetArtistsForAlbum(ctx context.Context, id int32) ([]*models.Artist, error)
	GetArtistsForTrack(ctx context.Context, id int32) ([]*models.Artist, error)
	GetTopArtistsPaginated(ctx context.Context, opts GetItemsOpts) (*PaginatedResponse[RankedItem[*models.Artist]], error)
	GetAllArtistAliases(ctx context.Context, id int32) ([]models.Alias, error)
	SaveArtist(ctx context.Context, opts SaveArtistOpts) (*models.Artist, error)
	SaveArtistAliases(ctx context.Context, id int32, aliases []string, source string) error
	UpdateArtist(ctx context.Context, opts UpdateArtistOpts) error
	SetPrimaryArtistAlias(ctx context.Context, id int32, alias string) error
	SetPrimaryAlbumArtist(ctx context.Context, id int32, artistId int32, value bool) error
	SetPrimaryTrackArtist(ctx context.Context, id int32, artistId int32, value bool) error
	DeleteArtist(ctx context.Context, id int32) error
	DeleteArtistAlias(ctx context.Context, id int32, alias string) error
	MergeArtists(ctx context.Context, fromId, toId int32, replaceImage bool) error
	SearchArtists(ctx context.Context, q string, limit int) ([]*models.Artist, error)
	CountArtists(ctx context.Context, timeframe Timeframe) (int64, error)
	CountNewArtists(ctx context.Context, timeframe Timeframe) (int64, error)
	NewArtistDiscovery(ctx context.Context, timeframe Timeframe) (Discovery, error)
	ArtistsWithoutImages(ctx context.Context, from int32) ([]*models.Artist, error)
	// RandomArtistWithoutImage picks where a bounded backfill starts, or 0 when none is pending.
	RandomArtistWithoutImage(ctx context.Context) (int32, error)
	// SetArtistImageIfMissing keeps any image saved while an automatic lookup was running.
	SetArtistImageIfMissing(ctx context.Context, id int32, image uuid.UUID, source string) (bool, error)
}

type AlbumStore interface {
	GetAlbum(ctx context.Context, opts GetAlbumOpts) (*models.Album, error)
	GetAlbumWithNoMbzIDByTitles(ctx context.Context, artistId int32, titles []string) (*models.Album, error)
	GetTopAlbumsPaginated(ctx context.Context, opts GetItemsOpts) (*PaginatedResponse[RankedItem[*models.Album]], error)
	GetAllAlbumAliases(ctx context.Context, id int32) ([]models.Alias, error)
	SaveAlbum(ctx context.Context, opts SaveAlbumOpts) (*models.Album, error)
	SaveAlbumAliases(ctx context.Context, id int32, aliases []string, source string) error
	UpdateAlbum(ctx context.Context, opts UpdateAlbumOpts) error
	SetPrimaryAlbumAlias(ctx context.Context, id int32, alias string) error
	AddArtistsToAlbum(ctx context.Context, opts AddArtistsToAlbumOpts) error
	DeleteAlbum(ctx context.Context, id int32) error
	DeleteAlbumAlias(ctx context.Context, id int32, alias string) error
	MergeAlbums(ctx context.Context, fromId, toId int32, replaceImage bool) error
	SearchAlbums(ctx context.Context, q string, limit int) ([]*models.Album, error)
	CountAlbums(ctx context.Context, timeframe Timeframe) (int64, error)
	CountNewAlbums(ctx context.Context, timeframe Timeframe) (int64, error)
	NewAlbumDiscovery(ctx context.Context, timeframe Timeframe) (Discovery, error)
	AlbumsWithoutImages(ctx context.Context, from int32) ([]*models.Album, error)
	// RandomAlbumWithoutImage is the album counterpart of RandomArtistWithoutImage.
	RandomAlbumWithoutImage(ctx context.Context) (int32, error)
	// SetAlbumImageIfMissing keeps any image saved while an automatic lookup was running.
	SetAlbumImageIfMissing(ctx context.Context, id int32, image uuid.UUID, source string) (bool, error)
}

type TrackStore interface {
	GetTrack(ctx context.Context, opts GetTrackOpts) (*models.Track, error)
	GetTracksWithNoDurationButHaveMbzID(ctx context.Context, from int32) ([]*models.Track, error)
	// RandomTrackWithNoDuration picks where the duration backfill starts, or 0 when none is pending.
	RandomTrackWithNoDuration(ctx context.Context) (int32, error)
	GetTopTracksPaginated(ctx context.Context, opts GetItemsOpts) (*PaginatedResponse[RankedItem[*models.Track]], error)
	GetAllTrackAliases(ctx context.Context, id int32) ([]models.Alias, error)
	SaveTrack(ctx context.Context, opts SaveTrackOpts) (*models.Track, error)
	SaveTrackAliases(ctx context.Context, id int32, aliases []string, source string) error
	UpdateTrack(ctx context.Context, opts UpdateTrackOpts) error
	SetPrimaryTrackAlias(ctx context.Context, id int32, alias string) error
	DeleteTrack(ctx context.Context, id int32) error
	DeleteTrackAlias(ctx context.Context, id int32, alias string) error
	MergeTracks(ctx context.Context, fromId, toId int32) error
	UndoTrackMerge(ctx context.Context, fromId, toId int32) error
	SearchTracks(ctx context.Context, q string) ([]*models.Track, error)
	CountTracks(ctx context.Context, timeframe Timeframe) (int64, error)
	CountNewTracks(ctx context.Context, timeframe Timeframe) (int64, error)
	NewTrackDiscovery(ctx context.Context, timeframe Timeframe) (Discovery, error)
	AddArtistsToAlbum(ctx context.Context, opts AddArtistsToAlbumOpts) error
}

type ListenStore interface {
	GetListeningFingerprint(ctx context.Context, tf Timeframe, includeDiscovery bool) (ListeningFingerprint, error)
	GetListenDistribution(ctx context.Context, intervals []ListenInterval) ([]ListenDistribution, error)
	GetRediscovery(ctx context.Context, cutoff, now time.Time) (Rediscovery, error)
	GetListensPaginated(ctx context.Context, opts GetItemsOpts) (*PaginatedResponse[*models.Listen], error)
	// GetSessionListens feeds the read-only listening sessions of the history page (ISSUE-095).
	GetSessionListens(ctx context.Context, cursor SessionListen, newer bool, limit int) ([]SessionListen, error)
	// GetPeriodSessionListens reads the dated rows of an interval for the sessions view of the
	// history page (ISSUE-368). A limit of zero reads them all.
	GetPeriodSessionListens(ctx context.Context, from, to int64, oldestFirst bool, limit int) ([]SessionListen, error)
	GetListenActivity(ctx context.Context, opts ListenActivityOpts) ([]ListenActivityItem, error)
	GetInterest(ctx context.Context, opts GetInterestOpts) ([]InterestBucket, error)
	SaveManualListen(ctx context.Context, opts SaveListenOpts) (bool, error)
	DeleteListen(ctx context.Context, trackId int32, listenedAt time.Time) error
	DeleteListenEvent(ctx context.Context, eventID string) error
	CountListens(ctx context.Context, timeframe Timeframe) (int64, error)
	CountListensToItem(ctx context.Context, opts TimeListenedOpts) (int64, error)
	CountTimeListened(ctx context.Context, timeframe Timeframe) (int64, error)
	CountTimeListenedToItem(ctx context.Context, opts TimeListenedOpts) (int64, error)
	GetFirstListenUnix(ctx context.Context) (int64, error)
	GetActiveDays(ctx context.Context, tf Timeframe) (int, error)
	GetListenStreak(ctx context.Context, opts ListenActivityOpts) (int, error)
	GetLongestListenStreak(ctx context.Context, opts ListenActivityOpts) (int, error)
}

type UserStore interface {
	BootstrapAdministrator(ctx context.Context, opts BootstrapAdminOpts) (bool, error)
	SaveAuthenticatedSession(ctx context.Context, userID int32, passwordHash []byte, expiresAt time.Time, persistent bool) (*models.Session, error)
	GetUserBySession(ctx context.Context, sessionId uuid.UUID) (*models.User, error)
	GetUserByUsername(ctx context.Context, username string) (*models.User, error)
	GetAdminUser(ctx context.Context) (*models.User, error)
	SaveUser(ctx context.Context, opts SaveUserOpts) (*models.User, error)
	SaveApiKey(ctx context.Context, opts SaveApiKeyOpts) (*models.ApiKey, error)
	SaveSession(ctx context.Context, userId int32, expiresAt time.Time, persistent bool) (*models.Session, error)
	UpdateUser(ctx context.Context, opts UpdateUserOpts) error
	RefreshSession(ctx context.Context, sessionId uuid.UUID, expiresAt time.Time) error
	DeleteSession(ctx context.Context, sessionId uuid.UUID) error
	CountUsers(ctx context.Context) (int64, error)
}

type ImageStore interface {
	ImageHasAssociation(ctx context.Context, image uuid.UUID) (bool, error)
	GetImageSource(ctx context.Context, image uuid.UUID) (string, error)
	GetUserUploadedImageIDs(ctx context.Context) ([]uuid.UUID, error)
}

type ExportStore interface {
	// RecordingFeedback exports portable preferences, including orphan favorites.
	RecordingFeedback(context.Context) ([]RecordingFeedback, error)
	GetExportPage(ctx context.Context, opts GetExportPageOpts) ([]*ExportItem, error)
	// ArchiveImages returns the covers of the "artist" or "album" items of a package (ISSUE-103).
	ArchiveImages(ctx context.Context, kind string, ids []int32) (map[int32]ArchiveImage, error)
}

type DB interface {
	RecordingFeedbackReader
	// ListenBrainz history has a separate timestamp pagination contract.
	ListenBrainzHistoryStore
	ListenDeletionStore
	ListenBrainzStore
	ListenBrainzArtistEvolutionStore
	ListenBrainzDailyActivityStore
	ListenBrainzGenreActivityStore
	AdmitOccurrence(context.Context, ingest.Batch) ([]ingest.Result, error)
	ProfileStore
	ArtistStore
	AlbumStore
	TrackStore
	ListenStore
	UserStore
	ImageStore
	ExportStore
	Ping(ctx context.Context) error
	Close(ctx context.Context)
	PurgeAllData(ctx context.Context) error
}

// ProfileStore keeps public listening identities independent of admin accounts.
// Creation and deletion of accounts/profiles are only reachable through the
// AsRoot variants; the session-less helpers exist only as test-only concrete
// methods on *sqlite.Sqlite and are deliberately absent from this interface,
// so production code cannot create or delete a profile without a root session.
type ProfileStore interface {
	CreateListeningProfileAsRoot(ctx context.Context, session uuid.UUID, name, slug, icon, token string) (*models.ListeningProfile, error)
	DeleteListeningProfileAsRoot(ctx context.Context, session uuid.UUID, id int32, slug, name string, count int64) error
	SetProfileAvatar(ctx context.Context, id int32, image, icon, color *string) error
	SetProfileHomeHidden(ctx context.Context, id int32, hidden string) error
	ProfileListenCount(ctx context.Context, id int32) (int64, error)
	ListListeningProfiles(ctx context.Context) ([]models.ListeningProfile, error)
	SearchListeningProfiles(ctx context.Context, term string, limit int) ([]models.ListeningProfile, error)
	GetListeningProfile(ctx context.Context, slug string) (*models.ListeningProfile, error)
	GetListeningProfileByID(ctx context.Context, id int32) (*models.ListeningProfile, error)
	GetProfileByAPIKey(ctx context.Context, key string) (*models.ListeningProfile, error)
	UpdateListeningProfile(ctx context.Context, id int32, displayName string, slug *string, requireLogin *bool) error
	GetApiKeysByProfileID(ctx context.Context, id int32) ([]models.ApiKey, error)
	DeleteProfileApiKey(ctx context.Context, id, profileID int32) error
	UpdateProfileApiKeyLabel(ctx context.Context, id, profileID int32, label string) error
	GetProfileRelay(ctx context.Context, id int32) (string, string, error)
	SetProfileRelay(ctx context.Context, id int32, url, token string) error
	DisableProfileRelay(ctx context.Context, id int32) error
}

// ListeningImageStore checks image eligibility before serving a cached variant.
type ListeningImageStore interface {
	ListeningImageExists(ctx context.Context, image uuid.UUID, profileID, playingTrackID int32) (bool, error)
	DirectoryAvatarExists(ctx context.Context, image uuid.UUID) (bool, error)
}

// Discovery carries period-only novelty statistics; ID is a representative occurrence for tracks.
// It is internal presentation data, never part of the summary JSON contract.
type Discovery struct {
	Unique int64
	Count  int64
	ID     int32
	Plays  int64
}
