package images

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

const caaBaseUrl = "https://coverartarchive.org"

var (
	subsonicImages = Descriptor{Name: "Subsonic", ArtistPriority: 10, AlbumPriority: 10}
	archiveImages  = Descriptor{Name: "Cover Art Archive", AlbumPriority: 20}
	lastFMImages   = Descriptor{Name: "Last.fm", ArtistPriority: 30, AlbumPriority: 30}
	deezerImages   = Descriptor{Name: "Deezer", ArtistPriority: 20, AlbumPriority: 40}
)

// ImageSourceOpts selects the providers to register at startup and carries their settings (#112).
// LastFMApiKey and SubsonicParams are credentials: never log or format this struct.
type ImageSourceOpts struct {
	EnableCAA      bool
	EnableDeezer   bool
	EnableSubsonic bool
	EnableLastFM   bool

	UserAgent      string
	LastFMApiKey   string
	SubsonicURL    string
	SubsonicParams string
}

// NewConfiguredRegistry registers the available providers using their default search priorities.
func NewConfiguredRegistry(opts ImageSourceOpts) *Registry {
	r := &Registry{}
	userAgent := opts.UserAgent
	if opts.EnableSubsonic {
		registerSubsonic(r, NewSubsonicClient(opts.SubsonicURL, opts.SubsonicParams, userAgent))
	}
	if opts.EnableCAA {
		// Its image probes use the same identification as the other providers.
		r.Register(archiveImages, providerAdapter{album: func(ctx context.Context, album AlbumImageOpts) (string, error) {
			return coverArchiveImage(ctx, album, userAgent)
		}})
	}
	if opts.EnableLastFM {
		registerLastFM(r, NewLastFMClient(opts.LastFMApiKey, userAgent))
	}
	if opts.EnableDeezer {
		registerDeezer(r, NewDeezerClient(userAgent))
	}
	return r
}

// providerAdapter maps the existing client methods to the common lookup options.
type providerAdapter struct {
	artist func(context.Context, ArtistImageOpts) (string, error)
	album  func(context.Context, AlbumImageOpts) (string, error)
	stop   func()
}

// GetArtistImage calls the artist lookup for a provider with artist support.
func (p providerAdapter) GetArtistImage(ctx context.Context, opts ArtistImageOpts) (string, error) {
	return p.artist(ctx, opts)
}

// GetAlbumImage calls the album lookup for a provider with album support.
func (p providerAdapter) GetAlbumImage(ctx context.Context, opts AlbumImageOpts) (string, error) {
	return p.album(ctx, opts)
}

// Shutdown stops the client's queue if it owns one.
func (p providerAdapter) Shutdown() {
	if p.stop != nil {
		p.stop()
	}
}

// registerSubsonic preserves lookup by artist MBID and by all credited names for an album.
func registerSubsonic(r *Registry, c *SubsonicClient) {
	r.Register(subsonicImages, providerAdapter{
		stop: c.Shutdown,
		artist: func(ctx context.Context, opts ArtistImageOpts) (string, error) {
			if len(opts.Aliases) == 0 {
				return "", nil
			}
			return c.GetArtistImage(ctx, opts.MBID, opts.Aliases[0])
		},
		album: func(ctx context.Context, opts AlbumImageOpts) (string, error) {
			img, err := c.GetAlbumImage(ctx, opts.ReleaseMbzID, opts.Artists, opts.Album)
			return optionalAlbumImage(ctx, subsonicImages.Name, img, err)
		},
	})
}

// registerLastFM uses the first credited name and skips albums without a credited artist.
func registerLastFM(r *Registry, c *LastFMClient) {
	r.Register(lastFMImages, providerAdapter{
		stop: c.Shutdown,
		artist: func(ctx context.Context, opts ArtistImageOpts) (string, error) {
			if len(opts.Aliases) == 0 {
				return "", nil
			}
			return c.GetArtistImage(ctx, opts.MBID, opts.Aliases[0])
		},
		album: func(ctx context.Context, opts AlbumImageOpts) (string, error) {
			if len(opts.Artists) == 0 {
				return "", nil
			}
			img, err := c.GetAlbumImage(ctx, opts.ReleaseMbzID, opts.Artists[0], opts.Album)
			return optionalAlbumImage(ctx, lastFMImages.Name, img, err)
		},
	})
}

// optionalAlbumImage keeps an album lookup best effort: its error is logged and not returned.
func optionalAlbumImage(ctx context.Context, name, img string, err error) (string, error) {
	if err != nil {
		logger.FromContext(ctx).Debug().Err(err).Str("provider", name).Msg("GetAlbumImage: Album lookup failed")
	}
	return img, nil
}

// registerDeezer keeps alias and credit matching and reports a failed final album lookup.
func registerDeezer(r *Registry, c *DeezerClient) {
	r.Register(deezerImages, providerAdapter{
		stop: c.Shutdown,
		artist: func(ctx context.Context, opts ArtistImageOpts) (string, error) {
			return c.GetArtistImages(ctx, opts.Aliases)
		},
		album: func(ctx context.Context, opts AlbumImageOpts) (string, error) {
			return c.GetAlbumImages(ctx, opts.Artists, opts.Album)
		},
	})
}

// coverArchiveImage tries the specific release before the release group.
func coverArchiveImage(ctx context.Context, opts AlbumImageOpts, userAgent string) (string, error) {
	if id := opts.ReleaseMbzID; id != nil && *id != uuid.Nil {
		url := caaBaseUrl + "/release/" + id.String() + "/front"
		if err := imagefetch.Validate(ctx, url, userAgent, false); err == nil {
			return url, nil
		}
	}
	if id := opts.ReleaseGroupMbzID; id != nil && *id != uuid.Nil {
		url := caaBaseUrl + "/release-group/" + id.String() + "/front"
		if err := imagefetch.Validate(ctx, url, userAgent, false); err == nil {
			return url, nil
		}
	}
	return "", nil
}
