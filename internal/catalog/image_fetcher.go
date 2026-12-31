package catalog

import (
	"context"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

const (
	imageFetchWorkers = 2
	// imageFetchBacklog is the global limit of waiting lookups; a full backlog drops the request.
	imageFetchBacklog = 64
	imageFetchTimeout = 2 * time.Minute
	// imageFetchRetryAfter keeps page reloads from asking the providers again after a miss.
	// It lives in memory only: the schema has no record of attempts.
	imageFetchRetryAfter = time.Hour
	imageFetchMaxMisses  = 10000
)

type imageFetchStore interface {
	db.ArtistStore
	db.AlbumStore
}

type imageRequest struct {
	kind string
	id   int32
}

// ImageFetcher looks up the image of an artist or album when its page is opened without one
// (ISSUE-307). Each item has at most one lookup waiting or running.
type ImageFetcher struct {
	store   imageFetchStore
	sources *images.Registry
	// paused holds lookups while something else may still bring the original cover.
	paused func() bool
	jobs   chan imageRequest

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	pending map[imageRequest]bool
	missed  map[imageRequest]time.Time
	wg      sync.WaitGroup
}

// NewImageFetcher binds the image registry and ignores requests until Start is called.
func NewImageFetcher(store imageFetchStore, sources *images.Registry, paused func() bool) *ImageFetcher {
	if paused == nil {
		paused = func() bool { return false }
	}
	return &ImageFetcher{
		store: store, sources: sources, paused: paused, jobs: make(chan imageRequest, imageFetchBacklog),
		pending: map[imageRequest]bool{}, missed: map[imageRequest]time.Time{},
	}
}

// Start launches the workers; the context ends them.
func (f *ImageFetcher) Start(ctx context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started || f.stopped {
		return
	}
	f.started = true
	ctx, f.cancel = context.WithCancel(ctx)
	for range imageFetchWorkers {
		f.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case request := <-f.jobs:
					f.run(ctx, request)
				}
			}
		})
	}
}

// Shutdown cancels the lookups and returns a channel closed once the workers are gone.
func (f *ImageFetcher) Shutdown() <-chan struct{} {
	f.mu.Lock()
	f.stopped = true
	if f.cancel != nil {
		f.cancel()
	}
	f.mu.Unlock()
	done := make(chan struct{})
	go func() { f.wg.Wait(); close(done) }()
	return done
}

// Request queues one lookup for kind "artist" or "album" and never blocks the caller.
func (f *ImageFetcher) Request(kind string, id int32) {
	if f == nil || kind != "artist" && kind != "album" || f.paused() {
		return
	}
	request := imageRequest{kind, id}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.started || f.stopped || f.pending[request] || time.Since(f.missed[request]) < imageFetchRetryAfter {
		return
	}
	select {
	case f.jobs <- request:
		f.pending[request] = true
	default:
	}
}

// run rereads the item, because its image may have arrived while the request was waiting.
func (f *ImageFetcher) run(ctx context.Context, request imageRequest) {
	ctx, cancel := context.WithTimeout(ctx, imageFetchTimeout)
	defer cancel()
	missed := false
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.pending, request)
		if missed {
			if len(f.missed) >= imageFetchMaxMisses {
				clear(f.missed)
			}
			f.missed[request] = time.Now()
		}
	}()
	if f.paused() {
		return
	}
	l := logger.FromContext(ctx)
	switch request.kind {
	case "artist":
		artist, err := f.store.GetArtist(ctx, db.GetArtistOpts{ID: request.id})
		if err != nil {
			l.Debug().Err(err).Msg("ImageFetcher: Cannot read artist")
			return
		}
		if imageurl.ID(artist.Image) == uuid.Nil {
			missed = !fetchArtistImage(ctx, f.store, f.sources, artist, f.paused) && !f.paused()
		}
	case "album":
		album, err := f.store.GetAlbum(ctx, db.GetAlbumOpts{ID: request.id})
		if err != nil {
			l.Debug().Err(err).Msg("ImageFetcher: Cannot read album")
			return
		}
		if imageurl.ID(album.Image) == uuid.Nil {
			missed = !fetchAlbumImage(ctx, f.store, f.sources, album, f.paused) && !f.paused()
		}
	}
}
