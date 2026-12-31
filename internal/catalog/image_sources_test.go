package catalog

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/images"
)

type imageFixture struct {
	artist func(context.Context, images.ArtistImageOpts) (string, error)
	album  func(context.Context, images.AlbumImageOpts) (string, error)
}

// GetArtistImage calls the configured artist fixture.
func (f imageFixture) GetArtistImage(ctx context.Context, opts images.ArtistImageOpts) (string, error) {
	return f.artist(ctx, opts)
}

// GetAlbumImage calls the configured album fixture.
func (f imageFixture) GetAlbumImage(ctx context.Context, opts images.AlbumImageOpts) (string, error) {
	return f.album(ctx, opts)
}

// fixtureImages registers only the lookup functions a test supplies.
func fixtureImages(f imageFixture) *images.Registry {
	sources := &images.Registry{}
	d := images.Descriptor{Name: "fixture"}
	if f.artist != nil {
		d.ArtistPriority = 1
	}
	if f.album != nil {
		d.AlbumPriority = 1
	}
	sources.Register(d, f)
	return sources
}
