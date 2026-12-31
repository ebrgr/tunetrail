// Package images finds artist photos and album covers using configured providers.
package images

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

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

// Provider looks up images for the entities it supports. Its errors are logged, so they must not
// carry credentials, request addresses or text sent by the source.
type Provider interface {
	GetArtistImage(context.Context, ArtistImageOpts) (string, error)
	GetAlbumImage(context.Context, AlbumImageOpts) (string, error)
}

// Descriptor sets the search order independently for artists and albums. Zero means unsupported.
type Descriptor struct {
	Name           string
	ArtistPriority int
	AlbumPriority  int
}

type lookup[T any] struct {
	name     string
	priority int
	find     func(context.Context, T) (string, error)
}

// Registry holds the enabled image providers. Register them before sharing the registry with workers.
type Registry struct {
	artists  []lookup[ArtistImageOpts]
	albums   []lookup[AlbumImageOpts]
	shutdown []func()
}

// Register adds an enabled provider and takes ownership of its shutdown, when supported.
func (r *Registry) Register(d Descriptor, p Provider) {
	if d.ArtistPriority > 0 {
		r.artists = registerLookup(r.artists, lookup[ArtistImageOpts]{d.Name, d.ArtistPriority, p.GetArtistImage})
	}
	if d.AlbumPriority > 0 {
		r.albums = registerLookup(r.albums, lookup[AlbumImageOpts]{d.Name, d.AlbumPriority, p.GetAlbumImage})
	}
	if client, ok := p.(interface{ Shutdown() }); ok {
		r.shutdown = append(r.shutdown, client.Shutdown)
	}
}

// registerLookup keeps each search in priority order, breaking ties by registration order.
func registerLookup[T any](chain []lookup[T], entry lookup[T]) []lookup[T] {
	chain = append(chain, entry)
	slices.SortStableFunc(chain, func(a, b lookup[T]) int { return cmp.Compare(a.priority, b.priority) })
	return chain
}

// Shutdown cancels the request queues of the registered clients.
func (r *Registry) Shutdown() {
	for _, stop := range r.shutdown {
		stop()
	}
}

// GetArtistImage returns the first usable photo from the artist providers.
func (r *Registry) GetArtistImage(ctx context.Context, opts ArtistImageOpts) (string, error) {
	var chain []lookup[ArtistImageOpts]
	if r != nil {
		chain = r.artists
	}
	img, _ := findImage(ctx, "GetArtistImage", chain, opts)
	return img, nil
}

// GetAlbumImage returns the first usable cover, or the last provider's error if it reports one.
func (r *Registry) GetAlbumImage(ctx context.Context, opts AlbumImageOpts) (string, error) {
	var chain []lookup[AlbumImageOpts]
	if r != nil {
		chain = r.albums
	}
	return findImage(ctx, "GetAlbumImage", chain, opts)
}

// findImage keeps trying providers on misses and failures, and logs why each one failed.
func findImage[T any](ctx context.Context, operation string, chain []lookup[T], opts T) (string, error) {
	l := logger.FromContext(ctx)
	if len(chain) == 0 {
		l.Warn().Msg(operation + ": No image providers are enabled")
		return "", nil
	}
	var lastErr error
	for _, entry := range chain {
		img, err := entry.find(ctx, opts)
		if err == nil && img != "" {
			return img, nil
		}
		if err != nil {
			l.Debug().Err(err).Str("provider", entry.name).Msg(operation + ": Image lookup failed")
		}
		lastErr = err
	}
	return "", lastErr
}

// ValidateImageURL keeps the legacy call signature with a bounded timeout.
func ValidateImageURL(raw string) error { return ValidateImageURLContext(context.Background(), raw) }

// ValidateImageURLContext validates an image source with cancellation and redirect limits.
func ValidateImageURLContext(ctx context.Context, raw string) error {
	return imagefetch.Validate(ctx, raw, true)
}
