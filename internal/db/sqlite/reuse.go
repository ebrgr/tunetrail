package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
)

// The all-time Home (#56) and Rewind share page (#61) pin the data generation before
// their aggregates. A value is reused only under the generation, listens and options
// that produced it. Contexts without a pin read the database directly.

// reuseBytes bounds the approximate memory of all kept values. Time zones and other request
// parameters only rotate entries inside it.
const reuseBytes = 8 << 20

type reusePinKey struct{}

type reusePin struct {
	store   *Sqlite
	version int64
}

// reuseKey holds everything that changes a result besides the generation. The listens inside an
// interval are identified by its start and by the newest of them: its end moves with the clock,
// and a listen dated in the future enters by changing last.
type reuseKey struct {
	kind    string
	profile int32
	zone    string // Only for results grouped by local time; see reuseEntry.zone.
	from    int64
	last    sql.NullInt64
	shape   string
}

type reuseEntry struct {
	value any
	// Zone names are not unique, so the rules are compared too, as in historicalStatsCache.
	zone *time.Location
	size int
	used uint64
}

type reuseFlightKey struct {
	version int64
	key     reuseKey
}

// reuseFlight is one running read. Its fields are written before done is closed. Without a value
// or an error the reader gave up, and a waiting request must read for itself.
type reuseFlight struct {
	done  chan struct{}
	zone  *time.Location
	value any
	ok    bool
	err   error
}

// reuseCache holds the values of one generation only: a newer one empties it.
type reuseCache struct {
	mu      sync.Mutex
	version int64
	entries map[reuseKey]*reuseEntry
	flights map[reuseFlightKey]*reuseFlight
	size    int
	clock   uint64
	limit   int // Tests lower it; zero means reuseBytes.
}

// ReuseReads pins the current data generation to a request, allowing its aggregate reads to share
// results with other requests of the same generation. It must run before the first read.
func (s *Sqlite) ReuseReads(ctx context.Context) context.Context {
	if s.changes == nil {
		return ctx
	}
	version, err := s.dataVersion(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logger.FromContext(ctx).Err(err).Msg("Data generation unavailable; reading without reuse")
		}
		return ctx
	}
	// A negative number means a long write is running: it never repeats, so nothing could be shared.
	if version < 0 {
		return ctx
	}
	return context.WithValue(ctx, reusePinKey{}, reusePin{s, version})
}

// reuseRead returns the kept value of key or runs read once for all concurrent requests. to is the
// inclusive end of the interval, the same one read uses. clone returns an independent copy and its
// approximate size, so callers can never change a kept value.
func reuseRead[T any](ctx context.Context, s *Sqlite, key reuseKey, zone *time.Location, to int64, clone func(T) (T, int), read func() (T, error)) (T, error) {
	var none T
	pin, ok := ctx.Value(reusePinKey{}).(reusePin)
	key.profile = db.ProfileID(ctx)
	if !ok || pin.store != s || key.profile <= 0 {
		return read()
	}
	if zone != nil {
		key.zone = zone.String()
	}
	err := s.db.QueryRowContext(ctx, `SELECT MAX(listened_at) FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ?`,
		key.profile, key.from, to).Scan(&key.last)
	if err != nil {
		return none, fmt.Errorf("reuse %s: newest listen: %w", key.kind, err)
	}
	c := &s.reuse
	flightKey := reuseFlightKey{pin.version, key}
	for {
		c.mu.Lock()
		if pin.version > c.version {
			c.version, c.entries, c.size = pin.version, nil, 0
		}
		if pin.version < c.version {
			// The data changed after this request started; its values are of no use to others.
			c.mu.Unlock()
			return read()
		}
		if entry := c.entries[key]; entry != nil && reflect.DeepEqual(entry.zone, zone) {
			c.clock++
			entry.used = c.clock
			c.mu.Unlock()
			value, _ := clone(entry.value.(T))
			return value, nil
		}
		flight := c.flights[flightKey]
		if flight == nil {
			flight = &reuseFlight{done: make(chan struct{}), zone: zone}
			if c.flights == nil {
				c.flights = map[reuseFlightKey]*reuseFlight{}
			}
			c.flights[flightKey] = flight
			c.mu.Unlock()
			return reuseFill(ctx, c, flightKey, flight, clone, read)
		}
		c.mu.Unlock()
		if !reflect.DeepEqual(flight.zone, zone) {
			return read()
		}
		select {
		case <-flight.done:
		case <-ctx.Done():
			return none, ctx.Err()
		}
		if flight.ok {
			value, _ := clone(flight.value.(T))
			return value, nil
		}
		if flight.err != nil {
			return none, flight.err
		}
	}
}

// reuseFill runs the read of one flight. A failed or canceled read is never kept, and a
// cancellation is not passed on to the requests that were waiting for it.
func reuseFill[T any](ctx context.Context, c *reuseCache, key reuseFlightKey, flight *reuseFlight, clone func(T) (T, int), read func() (T, error)) (T, error) {
	defer func() {
		c.mu.Lock()
		delete(c.flights, key)
		c.mu.Unlock()
		close(flight.done)
	}()
	value, err := read()
	if err != nil {
		if ctx.Err() == nil {
			flight.err = err
		}
		return value, err
	}
	kept, size := clone(value)
	flight.value, flight.ok = kept, true
	c.mu.Lock()
	defer c.mu.Unlock()
	// A commit during the read has already moved the generation, so a value stored under the
	// pinned one cannot reach a later request.
	if c.version == key.version {
		c.store(key.key, &reuseEntry{value: kept, zone: flight.zone, size: size + 512})
	}
	return value, nil
}

// store keeps one entry and evicts the least recently used ones beyond the limit. The caller
// holds the lock.
func (c *reuseCache) store(key reuseKey, entry *reuseEntry) {
	limit := c.limit
	if limit == 0 {
		limit = reuseBytes
	}
	if entry.size > limit {
		return
	}
	if old := c.entries[key]; old != nil {
		c.size -= old.size
		delete(c.entries, key)
	}
	for c.size+entry.size > limit {
		var oldest reuseKey
		var used uint64
		for k, e := range c.entries {
			if used == 0 || e.used < used {
				oldest, used = k, e.used
			}
		}
		c.size -= c.entries[oldest].size
		delete(c.entries, oldest)
	}
	if c.entries == nil {
		c.entries = map[reuseKey]*reuseEntry{}
	}
	c.clock++
	entry.used = c.clock
	c.entries[key] = entry
	c.size += entry.size
}

// GetListeningFingerprint returns clock, recording and artist aggregates, reused under a pin (#56).
func (s *Sqlite) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, includeDiscovery bool) (db.ListeningFingerprint, error) {
	from, to := db.TimeframeToTimeRange(tf)
	tf.From, tf.To, tf.Resolved = from, to, true
	zone := tf.Timezone
	if zone == nil {
		zone = time.UTC
	}
	key := reuseKey{kind: "fingerprint", from: db.DatedListenFrom(from).Unix(), shape: fmt.Sprint(includeDiscovery)}
	return reuseRead(ctx, s, key, zone, to.Unix(), func(v db.ListeningFingerprint) (db.ListeningFingerprint, int) {
		v.ActiveDates = slices.Clone(v.ActiveDates)
		return v, 512 + 24*len(v.ActiveDates)
	}, func() (db.ListeningFingerprint, error) { return s.readListeningFingerprint(ctx, tf, includeDiscovery) })
}

// GetListenActivity counts listens per local civil day; unfiltered reads are reused under a pin (#56).
func (s *Sqlite) GetListenActivity(ctx context.Context, opts db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	if opts.ArtistID != 0 || opts.AlbumID != 0 || opts.TrackID != 0 || (opts.Month != 0 && opts.Year == 0) {
		return s.readListenActivity(ctx, opts)
	}
	from, to := listenActivityRange(opts)
	opts.Timeframe = &db.Timeframe{From: from, To: to, Resolved: true}
	zone := opts.Timezone
	if zone == nil {
		zone = time.UTC
	}
	key := reuseKey{kind: "activity", from: from.Unix()}
	return reuseRead(ctx, s, key, zone, to.Unix(), cloneSlice[db.ListenActivityItem](40),
		func() ([]db.ListenActivityItem, error) { return s.readListenActivity(ctx, opts) })
}

// GetListenDistribution reads the chart intervals of a profile, reused under a pin (#56).
func (s *Sqlite) GetListenDistribution(ctx context.Context, intervals []db.ListenInterval) ([]db.ListenDistribution, error) {
	read := func() ([]db.ListenDistribution, error) { return s.readListenDistribution(ctx, intervals) }
	if len(intervals) == 0 || len(intervals) > 32 {
		return read()
	}
	// The intervals are contiguous, so their starts and the newest listen define every count. The
	// reader rejects other lists, and errors are never kept; only the last end may move freely.
	var shape strings.Builder
	for i, b := range intervals {
		if !b.From.Before(b.To) || (i > 0 && !b.From.Equal(intervals[i-1].To)) {
			return read()
		}
		fmt.Fprintf(&shape, "%d,", b.From.Unix())
	}
	key := reuseKey{kind: "distribution", from: intervals[0].From.Unix(), shape: shape.String()}
	return reuseRead(ctx, s, key, nil, intervals[len(intervals)-1].To.Unix()-1, cloneSlice[db.ListenDistribution](16), read)
}

// ClientDistribution groups listens by the declared client, reused under a pin (#56).
func (s *Sqlite) ClientDistribution(ctx context.Context, tf db.Timeframe) ([]db.ClientCount, error) {
	// ISSUE-302: clip every range, including all-time, to the reliable dated cutoff so the
	// category sum matches the dated total of the temporal charts (study 094, section 7).
	from, to := db.StatisticsTimeRange(tf)
	from = db.DatedListenFrom(from)
	key := reuseKey{kind: "clients", from: from.Unix()}
	return reuseRead(ctx, s, key, nil, to.Unix(), func(v []db.ClientCount) ([]db.ClientCount, int) {
		size := 24 * len(v)
		for _, row := range v {
			size += len(row.Client)
		}
		return slices.Clone(v), size
	}, func() ([]db.ClientCount, error) { return s.readClientDistribution(ctx, from, to) })
}

// NewArtistDiscovery counts discoveries and unique artists. For a pinned share
// request, the generation fixes earlier listens and the range key fixes the candidates.
func (s *Sqlite) NewArtistDiscovery(ctx context.Context, tf db.Timeframe) (db.Discovery, error) {
	from, to := db.StatisticsTimeRange(tf)
	key := reuseKey{kind: "artist-discovery", from: from.Unix()}
	return reuseRead(ctx, s, key, nil, to.Unix(), func(v db.Discovery) (db.Discovery, int) {
		return v, 32
	}, func() (db.Discovery, error) { return s.readArtistDiscovery(ctx, from.Unix(), to.Unix()) })
}

// GetTopArtistsPaginated ranks the artists heard; the first page is reused under a pin (#56).
func (s *Sqlite) GetTopArtistsPaginated(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Artist]], error) {
	return reusePage(ctx, s, "artists", opts, s.readTopArtists, func(v db.RankedItem[*models.Artist]) (db.RankedItem[*models.Artist], int) {
		item := *v.Item
		item.Aliases, item.MbzID = slices.Clone(item.Aliases), clonePointer(item.MbzID)
		v.Item = &item
		return v, 1024 + len(item.Name)
	})
}

// GetTopAlbumsPaginated ranks the releases heard; the first page is reused under a pin (#56).
func (s *Sqlite) GetTopAlbumsPaginated(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Album]], error) {
	return reusePage(ctx, s, "albums", opts, s.readTopAlbums, func(v db.RankedItem[*models.Album]) (db.RankedItem[*models.Album], int) {
		item := *v.Item
		credits := creditBytes(item.Artists)
		item.Artists, item.MbzID = slices.Clone(item.Artists), clonePointer(item.MbzID)
		v.Item = &item
		return v, 1024 + len(item.Title) + credits
	})
}

// GetTopTracksPaginated ranks the recordings heard; the first page is reused under a pin (#56).
func (s *Sqlite) GetTopTracksPaginated(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Track]], error) {
	return reusePage(ctx, s, "tracks", opts, s.readTopTracks, func(v db.RankedItem[*models.Track]) (db.RankedItem[*models.Track], int) {
		item := *v.Item
		credits := creditBytes(item.Artists)
		item.Artists, item.MbzID = slices.Clone(item.Artists), clonePointer(item.MbzID)
		v.Item = &item
		return v, 1024 + len(item.Title) + len(item.AlbumTitle) + credits
	})
}

// GetListensPaginated lists the newest listens; the first page is reused under a pin (#56).
func (s *Sqlite) GetListensPaginated(ctx context.Context, opts db.GetItemsOpts) (*db.PaginatedResponse[*models.Listen], error) {
	return reusePage(ctx, s, "listens", opts, s.readListens, func(v *models.Listen) (*models.Listen, int) {
		item := *v
		credits := creditBytes(item.Track.Artists)
		item.Track.Artists, item.Track.Duration = slices.Clone(item.Track.Artists), clonePointer(item.Track.Duration)
		return &item, 1024 + len(item.Track.Title) + len(item.Client) + credits
	})
}

// reusePage shares an unfiltered first page. Filters, offsets and later pages always read, so the
// number of kept shapes does not depend on what a visitor asks for.
func reusePage[T any](ctx context.Context, s *Sqlite, kind string, opts db.GetItemsOpts,
	read func(context.Context, db.GetItemsOpts) (*db.PaginatedResponse[T], error), clone func(T) (T, int)) (*db.PaginatedResponse[T], error) {
	if opts.Offset != nil || opts.Page != 1 || opts.ArtistID != 0 || opts.AlbumID != 0 || opts.TrackID != 0 || opts.EventID != "" {
		return read(ctx, opts)
	}
	// Rankings drop undated listens from calendar periods; the history page never does.
	from, to := db.TimeframeToTimeRange(opts.Timeframe)
	opts.Timeframe.From, opts.Timeframe.To, opts.Timeframe.Resolved = from, to, true
	if kind != "listens" {
		from, _ = db.StatisticsTimeRange(opts.Timeframe)
	}
	key := reuseKey{kind: kind, from: from.Unix(), shape: fmt.Sprintf("%d/%s", opts.Limit, opts.TrackGrouping)}
	return reuseRead(ctx, s, key, nil, to.Unix(), func(v *db.PaginatedResponse[T]) (*db.PaginatedResponse[T], int) {
		page, total := *v, 128
		page.Items = make([]T, len(v.Items))
		for i, item := range v.Items {
			var size int
			page.Items[i], size = clone(item)
			total += size
		}
		return &page, total
	}, func() (*db.PaginatedResponse[T], error) {
		page, err := read(ctx, opts)
		if err == nil && page == nil {
			err = errors.New("empty page response")
		}
		return page, err
	})
}

// cloneSlice copies a slice of plain values of the given size.
func cloneSlice[T any](size int) func([]T) ([]T, int) {
	return func(v []T) ([]T, int) { return slices.Clone(v), size * len(v) }
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// creditBytes approximates the memory of an artist list.
func creditBytes(artists []models.SimpleArtist) int {
	size := 0
	for _, a := range artists {
		size += 32 + len(a.Name)
	}
	return size
}
