// package imagesrc defines interfaces for album and artist image providers
package images

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

type ImageSource struct {
	deezerEnabled   bool
	deezerC         *DeezerClient
	subsonicEnabled bool
	subsonicC       *SubsonicClient
	lastfmEnabled   bool
	lastfmC         *LastFMClient
	caaEnabled      bool
}
type ImageSourceOpts struct {
	UserAgent      string
	EnableCAA      bool
	EnableDeezer   bool
	EnableSubsonic bool
	EnableLastFM   bool
}

var once sync.Once
var imgsrc ImageSource

type ArtistImageOpts struct {
	Aliases []string
	MBID    *uuid.UUID
}

// artistMBIDConflicts reports whether the provider states a different ID for the artist.
func artistMBIDConflicts(want *uuid.UUID, reported string) bool {
	return want != nil && *want != uuid.Nil && reported != "" &&
		reported != uuid.Nil.String() && !strings.EqualFold(reported, want.String())
}

type AlbumImageOpts struct {
	Artists           []string
	Album             string
	ReleaseMbzID      *uuid.UUID
	ReleaseGroupMbzID *uuid.UUID
}

const caaBaseUrl = "https://coverartarchive.org"

// all functions are no-op if no providers are enabled
func Initialize(opts ImageSourceOpts) {
	once.Do(func() {
		if opts.EnableCAA {
			imgsrc.caaEnabled = true
		}
		if opts.EnableDeezer {
			imgsrc.deezerEnabled = true
			imgsrc.deezerC = NewDeezerClient()
		}
		if opts.EnableSubsonic {
			imgsrc.subsonicEnabled = true
			imgsrc.subsonicC = NewSubsonicClient()
		}
		if opts.EnableLastFM {
			imgsrc.lastfmEnabled = true
			imgsrc.lastfmC = NewLastFMClient()
		}
	})
}

// Shutdown cancels enabled provider queues and is safe when providers are disabled.
func Shutdown() {
	if imgsrc.deezerC != nil {
		imgsrc.deezerC.Shutdown()
	}
	if imgsrc.subsonicC != nil {
		imgsrc.subsonicC.Shutdown()
	}
	if imgsrc.lastfmC != nil {
		imgsrc.lastfmC.Shutdown()
	}
}

func GetArtistImage(ctx context.Context, opts ArtistImageOpts) (string, error) {
	l := logger.FromContext(ctx)
	if !imgsrc.deezerEnabled && !imgsrc.subsonicEnabled && !imgsrc.lastfmEnabled {
		l.Warn().Msg("GetArtistImage: No image providers are enabled")
		return "", nil
	}
	if imgsrc.subsonicEnabled {
		img, err := imgsrc.subsonicC.GetArtistImage(ctx, opts.MBID, opts.Aliases[0])
		if err != nil {
			l.Debug().Err(err).Msg("GetArtistImage: Could not find artist image from Subsonic")
		} else if img != "" {
			return img, nil
		}
	} else {
		l.Debug().Msg("GetArtistImage: Subsonic image fetching is disabled")
	}
	if imgsrc.deezerEnabled {
		img, err := imgsrc.deezerC.GetArtistImages(ctx, opts.Aliases)
		if err != nil {
			l.Debug().Err(err).Msg("GetArtistImage: Could not find artist image from Deezer")
		} else if img != "" {
			return img, nil
		}
	} else {
		l.Debug().Msg("GetArtistImage: Deezer image fetching is disabled")
	}
	if imgsrc.lastfmEnabled {
		img, err := imgsrc.lastfmC.GetArtistImage(ctx, opts.MBID, opts.Aliases[0])
		if err != nil {
			l.Debug().Err(err).Msg("GetArtistImage: Could not find artist image from LastFM")
		} else if img != "" {
			return img, nil
		}
	} else {
		l.Debug().Msg("GetArtistImage: LastFM image fetching is disabled")
	}
	return "", nil
}

// GetAlbumImage tries the configured album cover providers in order.
func GetAlbumImage(ctx context.Context, opts AlbumImageOpts) (string, error) {
	l := logger.FromContext(ctx)
	if imgsrc.subsonicEnabled {
		// All credited names are offered so a match on any of them counts (ISSUE-288).
		img, err := imgsrc.subsonicC.GetAlbumImage(ctx, opts.ReleaseMbzID, opts.Artists, opts.Album)
		if err != nil {
			l.Debug().Err(err).Msg("GetAlbumImage: Could not find artist image from Subsonic")
		}
		if img != "" {
			return img, nil
		}
		l.Debug().Msg("Could not find album cover from Subsonic")
	}
	if imgsrc.caaEnabled {
		l.Debug().Msg("Attempting to find album image from CoverArtArchive")
		if opts.ReleaseMbzID != nil && *opts.ReleaseMbzID != uuid.Nil {
			url := fmt.Sprintf(caaBaseUrl+"/release/%s/front", opts.ReleaseMbzID.String())
			if err := imagefetch.Validate(ctx, url, false); err == nil {
				return url, nil
			}
		}
		if opts.ReleaseGroupMbzID != nil && *opts.ReleaseGroupMbzID != uuid.Nil {
			url := fmt.Sprintf(caaBaseUrl+"/release-group/%s/front", opts.ReleaseGroupMbzID.String())
			if err := imagefetch.Validate(ctx, url, false); err == nil {
				return url, nil
			}
		}
	}
	// A release without credited artists has no name to ask Last.fm with (ISSUE-307).
	if imgsrc.lastfmEnabled && len(opts.Artists) > 0 {
		img, err := imgsrc.lastfmC.GetAlbumImage(ctx, opts.ReleaseMbzID, opts.Artists[0], opts.Album)
		if err != nil {
			// The API error may echo the request key.
			l.Debug().Msg("GetAlbumImage: Last.fm album lookup failed")
		}
		if img != "" {
			return img, nil
		}
		l.Debug().Msg("Could not find album cover from Last.fm")
	}
	if imgsrc.deezerEnabled {
		l.Debug().Msg("Attempting to find album image from Deezer")
		img, err := imgsrc.deezerC.GetAlbumImages(ctx, opts.Artists, opts.Album)
		if err != nil {
			l.Debug().Err(err).Msg("GetAlbumImage: Could not find artist image from Deezer")
			return "", err
		}
		return img, nil
	}
	l.Warn().Msg("GetAlbumImage: No image providers are enabled")
	return "", nil
}

// ValidateImageURL keeps the legacy call signature with a bounded timeout.
func ValidateImageURL(raw string) error { return ValidateImageURLContext(context.Background(), raw) }

// ValidateImageURLContext validates an image source with cancellation and redirect limits.
func ValidateImageURLContext(ctx context.Context, raw string) error {
	return imagefetch.Validate(ctx, raw, true)
}
