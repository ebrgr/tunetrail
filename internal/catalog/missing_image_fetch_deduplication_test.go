package catalog

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// fakeLookups supplies both providers with a counter; hit decides whether a URL is returned and
// release, when not nil, holds every lookup until it is closed.
func fakeLookups(hit bool, release chan struct{}) (*images.Registry, *atomic.Int32, *atomic.Int32) {
	artists, albums := new(atomic.Int32), new(atomic.Int32)
	answer := func(ctx context.Context) (string, error) {
		if release != nil {
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if !hit {
			return "", nil
		}
		return "https://images.example.test/fictional.jpg", nil
	}
	artist := func(ctx context.Context, _ images.ArtistImageOpts) (string, error) {
		artists.Add(1)
		return answer(ctx)
	}
	album := func(ctx context.Context, _ images.AlbumImageOpts) (string, error) {
		albums.Add(1)
		return answer(ctx)
	}
	return fixtureImages(imageFixture{artist: artist, album: album}), artists, albums
}

func fictionalCatalog(t *testing.T, count int) (*sqlite.Sqlite, []int32, []int32) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(ctx) })
	var artists, albums []int32
	for i := range count {
		artist, err := store.SaveArtist(ctx, db.SaveArtistOpts{Name: fmt.Sprintf("Fictional artist %d", i)})
		require.NoError(t, err)
		album, err := store.SaveAlbum(ctx, db.SaveAlbumOpts{Title: fmt.Sprintf("Fictional album %d", i), ArtistIDs: []int32{artist.ID}})
		require.NoError(t, err)
		artists, albums = append(artists, artist.ID), append(albums, album.ID)
	}
	return store, artists, albums
}

// TestStartupBackfillLimit caps provider lookups at the per-start limit.
func TestStartupBackfillLimit(t *testing.T) {
	store, _, _ := fictionalCatalog(t, startupBackfillLimit+5)
	sources, artists, albums := fakeLookups(false, nil)
	require.NoError(t, FetchMissingArtistImages(context.Background(), store, sources))
	require.NoError(t, FetchMissingAlbumImages(context.Background(), store, sources))
	require.EqualValues(t, startupBackfillLimit, artists.Load())
	require.EqualValues(t, startupBackfillLimit, albums.Load())
}

// TestImageFetcherDeduplicatesRequestsAndRespectsPause coalesces concurrent requests and skips paused work.
func TestImageFetcherDeduplicatesRequestsAndRespectsPause(t *testing.T) {
	ctx := context.Background()
	store, artists, albums := fictionalCatalog(t, 2)
	release := make(chan struct{})
	sources, artistCalls, albumCalls := fakeLookups(true, release)
	var paused atomic.Bool
	fetcher := NewImageFetcher(store, sources, paused.Load)
	t.Cleanup(func() { <-fetcher.Shutdown() })

	// Nothing is queued before Start, while a restore runs or for other kinds.
	fetcher.Request("artist", artists[0])
	fetcher.Start(ctx)
	paused.Store(true)
	fetcher.Request("artist", artists[0])
	paused.Store(false)
	fetcher.Request("track", 1)

	// Concurrent page loads of one item make a single lookup.
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			fetcher.Request("artist", artists[0])
			fetcher.Request("album", albums[0])
		})
	}
	wg.Wait()
	close(release)
	require.Eventually(t, func() bool {
		artist, err := store.GetArtist(ctx, db.GetArtistOpts{ID: artists[0]})
		require.NoError(t, err)
		album, err := store.GetAlbum(ctx, db.GetAlbumOpts{ID: albums[0]})
		require.NoError(t, err)
		return imageurl.ID(artist.Image) != uuid.Nil && imageurl.ID(album.Image) != uuid.Nil
	}, 5*time.Second, 10*time.Millisecond)
	require.EqualValues(t, 1, artistCalls.Load())
	require.EqualValues(t, 1, albumCalls.Load())

	// An item that already has its image is not looked up again.
	fetcher.Request("artist", artists[0])
	require.Never(t, func() bool { return artistCalls.Load() != 1 }, 100*time.Millisecond, 10*time.Millisecond)
}

// TestImageFetcherMissCooldown suppresses repeat lookups after an empty answer.
func TestImageFetcherMissCooldown(t *testing.T) {
	store, artists, _ := fictionalCatalog(t, 1)
	sources, calls, _ := fakeLookups(false, nil)
	fetcher := NewImageFetcher(store, sources, nil)
	fetcher.Start(context.Background())
	t.Cleanup(func() { <-fetcher.Shutdown() })
	fetcher.Request("artist", artists[0])
	require.Eventually(t, func() bool {
		fetcher.mu.Lock()
		defer fetcher.mu.Unlock()
		return len(fetcher.missed) == 1
	}, 5*time.Second, 10*time.Millisecond)
	fetcher.Request("artist", artists[0])
	require.Never(t, func() bool { return calls.Load() != 1 }, 100*time.Millisecond, 10*time.Millisecond)
}

// A lookup that finishes late must not replace an image saved in the meantime.
func TestAutomaticImageNeverReplaces(t *testing.T) {
	ctx := context.Background()
	store, artists, albums := fictionalCatalog(t, 1)
	kept := uuid.New()
	for _, set := range []func(context.Context, int32, uuid.UUID, string) (bool, error){store.SetArtistImageIfMissing, store.SetAlbumImageIfMissing} {
		id := artists[0]
		saved, err := set(ctx, id, kept, "User Upload")
		require.NoError(t, err)
		require.True(t, saved)
		saved, err = set(ctx, id, uuid.New(), "https://images.example.test/late.jpg")
		require.NoError(t, err)
		require.False(t, saved)
	}
	artist, err := store.GetArtist(ctx, db.GetArtistOpts{ID: artists[0]})
	require.NoError(t, err)
	require.Equal(t, kept, imageurl.ID(artist.Image))
	album, err := store.GetAlbum(ctx, db.GetAlbumOpts{ID: albums[0]})
	require.NoError(t, err)
	require.Equal(t, kept, imageurl.ID(album.Image))
}

// TestImageMissBackoff doubles the cooldown, caps it and starts over after a long gap.
func TestImageMissBackoff(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var miss imageMiss
	for _, hours := range []time.Duration{1, 2, 4, 8, 8} {
		miss = miss.afterMiss(now)
		require.Equal(t, hours*time.Hour, miss.next.Sub(now))
		now = miss.next
	}
	require.Equal(t, time.Hour, miss.afterMiss(now.Add(imageFetchRetryMax)).delay)
}

// TestImageMissDoesNotBlockManualSearch checks manual lookups during the cooldown
// and automatic lookups after booting with a replacement provider registry.
func TestImageMissDoesNotBlockManualSearch(t *testing.T) {
	store, artists, _ := fictionalCatalog(t, 1)
	sources, calls, _ := fakeLookups(false, nil)
	fetcher := NewImageFetcher(store, sources, nil)
	fetcher.Start(t.Context())
	t.Cleanup(func() { <-fetcher.Shutdown() })
	fetcher.Request("artist", artists[0])
	require.Eventually(t, func() bool {
		fetcher.mu.Lock()
		defer fetcher.mu.Unlock()
		return len(fetcher.missed) == 1
	}, time.Second, time.Millisecond)

	_, err := RefetchImage(t.Context(), store, sources, TestCache, "artist", artists[0], nil)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
	<-fetcher.Shutdown()

	sources, replacementCalls, _ := fakeLookups(false, nil)
	restarted := NewImageFetcher(store, sources, nil)
	restarted.Start(t.Context())
	t.Cleanup(func() { <-restarted.Shutdown() })
	restarted.Request("artist", artists[0])
	require.Eventually(t, func() bool { return replacementCalls.Load() == 1 }, time.Second, time.Millisecond)
}
