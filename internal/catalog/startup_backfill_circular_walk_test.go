package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// startAt replaces the random starting item of every backfill with a chosen one.
type startAt struct {
	*sqlite.Sqlite
	id int32
}

func (s startAt) RandomArtistWithoutImage(context.Context) (int32, error) { return s.id, nil }
func (s startAt) RandomAlbumWithoutImage(context.Context) (int32, error)  { return s.id, nil }
func (s startAt) RandomTrackWithNoDuration(context.Context) (int32, error) {
	return s.id, nil
}

// failingTracks records every duration lookup and always fails, like a permanently missing recording.
type failingTracks struct {
	mbz.MbzErrorCaller
	asked *[]uuid.UUID
}

func (f *failingTracks) GetTrack(_ context.Context, id uuid.UUID) (*mbz.MusicBrainzTrack, error) {
	*f.asked = append(*f.asked, id)
	return nil, errors.New("fictional permanent failure")
}

// pendingCatalog holds count pending items of each kind; every lookup of them fails.
type pendingCatalog struct {
	store           *sqlite.Sqlite
	artists, albums []int32
	tracks          []int32
	recordings      map[uuid.UUID]int
	names           map[string]int
}

func newPendingCatalog(t *testing.T, count int) pendingCatalog {
	t.Helper()
	store, artists, albums := fictionalCatalog(t, count)
	c := pendingCatalog{store: store, artists: artists, albums: albums, recordings: map[uuid.UUID]int{}, names: map[string]int{}}
	for i := range count {
		recording := uuid.New()
		track, err := store.SaveTrack(context.Background(), db.SaveTrackOpts{Title: fmt.Sprintf("Fictional track %d", i),
			AlbumID: albums[i], ArtistIDs: []int32{artists[i]}, RecordingMbzID: recording})
		require.NoError(t, err)
		c.tracks = append(c.tracks, track.ID)
		c.recordings[recording] = i
		c.names[fmt.Sprintf("Fictional artist %d", i)] = i
		c.names[fmt.Sprintf("Fictional album %d", i)] = i
	}
	return c
}

// run starts each backfill once and returns the positions (0 based) it tried, in order.
func (c pendingCatalog) run(t *testing.T, store interface {
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
}) (artists, albums, tracks []int) {
	t.Helper()
	oldArtist, oldAlbum := lookupArtistImage, lookupAlbumImage
	defer func() { lookupArtistImage, lookupAlbumImage = oldArtist, oldAlbum }()
	lookupArtistImage = func(_ context.Context, opts images.ArtistImageOpts) (string, error) {
		artists = append(artists, c.names[opts.Aliases[0]])
		return "", nil
	}
	lookupAlbumImage = func(_ context.Context, opts images.AlbumImageOpts) (string, error) {
		albums = append(albums, c.names[opts.Album])
		return "", nil
	}
	var asked []uuid.UUID
	ctx := context.Background()
	require.NoError(t, FetchMissingArtistImages(ctx, store))
	require.NoError(t, FetchMissingAlbumImages(ctx, store))
	require.NoError(t, BackfillTrackDurationsFromMusicBrainz(ctx, store, &failingTracks{asked: &asked}))
	for _, id := range asked {
		tracks = append(tracks, c.recordings[id])
	}
	return artists, albums, tracks
}

// span lists the positions from first to last, both included.
func span(first, last int) []int {
	var out []int
	for i := first; i <= last; i++ {
		out = append(out, i)
	}
	return out
}

// TestStartupBackfillWraps preserves circular order from each chosen starting position.
func TestStartupBackfillWraps(t *testing.T) {
	const count = startupBackfillLimit + 50
	c := newPendingCatalog(t, count)
	for _, tc := range []struct {
		name  string
		start int
		want  []int
	}{
		{"first item", 0, span(0, 99)},
		{"middle", 30, span(30, 129)},
		{"wraps to the beginning", 119, append(span(119, 149), span(0, 68)...)},
		{"last item", 149, append(span(149, 149), span(0, 98)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// IDs of each kind are sequential in this fixture, but are looked up by position.
			artists, _, _ := c.run(t, startAt{c.store, c.artists[tc.start]})
			_, albums, _ := c.run(t, startAt{c.store, c.albums[tc.start]})
			_, _, tracks := c.run(t, startAt{c.store, c.tracks[tc.start]})
			require.Equal(t, tc.want, artists)
			require.Equal(t, tc.want, albums)
			require.Equal(t, tc.want, tracks)
		})
	}
}

// With fewer items than the limit, a wrapped pass tries each one exactly once.
func TestStartupBackfillShortList(t *testing.T) {
	c := newPendingCatalog(t, 45)
	artists, _, _ := c.run(t, startAt{c.store, c.artists[30]})
	require.Equal(t, append(span(30, 44), span(0, 29)...), artists)
}

// Every item keeps failing, yet successive starts reach the ones beyond the first 100.
func TestStartupBackfillCoversEverything(t *testing.T) {
	const count = startupBackfillLimit + 50
	c := newPendingCatalog(t, count)
	seen := [3]map[int]bool{{}, {}, {}}
	// Each item is missed by one start with probability 1/3, so 60 starts leave none out.
	for range 60 {
		artists, albums, tracks := c.run(t, c.store)
		for kind, tried := range [][]int{artists, albums, tracks} {
			require.Len(t, tried, startupBackfillLimit)
			require.Len(t, slices.Compact(slices.Sorted(slices.Values(tried))), startupBackfillLimit)
			for _, position := range tried {
				seen[kind][position] = true
			}
		}
		if len(seen[0]) == count && len(seen[1]) == count && len(seen[2]) == count {
			return
		}
	}
	t.Fatalf("covered %d artists, %d albums and %d tracks of %d", len(seen[0]), len(seen[1]), len(seen[2]), count)
}
