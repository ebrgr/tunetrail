package sqlite

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// probe56 runs one reuseRead of a fixed key whose reader is supplied by the test.
func probe56(ctx context.Context, s *Sqlite, shape string, read func() ([]int64, error)) ([]int64, error) {
	return reuseRead(ctx, s, reuseKey{kind: "probe", shape: shape}, nil, 1<<40, cloneSlice[int64](8), read)
}

func constant56(calls *atomic.Int64, value int64) func() ([]int64, error) {
	return func() ([]int64, error) { calls.Add(1); return []int64{value}, nil }
}

// TestReuseGenerations56 ties a value to the generation read before its query.
func TestReuseGenerations56(t *testing.T) {
	s := mergeFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	var calls atomic.Int64
	read := func(ctx context.Context, value int64) int64 {
		t.Helper()
		v, err := probe56(ctx, s, "", constant56(&calls, value))
		require.NoError(t, err)
		return v[0]
	}
	// Without a pin every request reads.
	require.EqualValues(t, 1, read(ctx, 1))
	require.EqualValues(t, 2, read(ctx, 2))
	require.Empty(t, s.reuse.entries)

	pinned := s.ReuseReads(ctx)
	require.EqualValues(t, 3, read(pinned, 3))
	require.EqualValues(t, 3, read(s.ReuseReads(ctx), 4))
	require.EqualValues(t, 5, read(db.WithProfile(pinned, 2), 5), "another profile")
	// A write that no page shows keeps the value; any other one discards it.
	execSQL(t, s, `INSERT INTO users(id,username,password) VALUES(90,'reuse','x')`)
	pinned = s.ReuseReads(ctx)
	require.EqualValues(t, 6, read(pinned, 6))
	execSQL(t, s, `INSERT INTO sessions(id,user_id,created_at,expires_at) VALUES('s',90,1,2)`)
	require.EqualValues(t, 6, read(s.ReuseReads(ctx), 7))

	// A commit during the read must not leave its result for the next request.
	execSQL(t, s, `UPDATE tracks SET duration=181 WHERE id=1`)
	v, err := probe56(s.ReuseReads(ctx), s, "", func() ([]int64, error) {
		execSQL(t, s, `UPDATE tracks SET duration=182 WHERE id=1`)
		// Another request already moved the cache to the new generation.
		_, err := probe56(s.ReuseReads(ctx), s, "other", constant56(&calls, 0))
		return []int64{8}, err
	})
	require.NoError(t, err)
	require.EqualValues(t, 8, v[0])
	require.EqualValues(t, 9, read(s.ReuseReads(ctx), 9))
	// A request pinned before that write neither uses nor replaces the newer values.
	require.EqualValues(t, 10, read(pinned, 10))
	require.EqualValues(t, 9, read(s.ReuseReads(ctx), 11))
}

// TestReuseConcurrent56 shares one read, whatever its outcome, except when its request gives up.
func TestReuseConcurrent56(t *testing.T) {
	s := mergeFixture(t)
	ctx := s.ReuseReads(db.WithProfile(t.Context(), 1))
	var calls atomic.Int64
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			v, err := probe56(ctx, s, "shared", func() ([]int64, error) {
				calls.Add(1)
				<-release
				return []int64{7}, nil
			})
			if err != nil || len(v) != 1 || v[0] != 7 {
				t.Errorf("shared read: %v %v", v, err)
				return
			}
			v[0] = 0 // Each request owns its copy.
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())

	// The first request is canceled while another waits: the second reads for itself.
	leader, cancel := context.WithCancel(ctx)
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := probe56(leader, s, "canceled", func() ([]int64, error) {
			close(started)
			<-leader.Done()
			return nil, errors.New("interrupted")
		})
		done <- err
	}()
	<-started
	waiter := make(chan []int64, 1)
	go func() {
		v, err := probe56(ctx, s, "canceled", func() ([]int64, error) { return []int64{3}, nil })
		if err != nil {
			t.Error(err)
		}
		waiter <- v
	}()
	// A waiting request can leave without disturbing the read.
	impatient, leave := context.WithTimeout(ctx, 10*time.Millisecond)
	defer leave()
	_, err := probe56(impatient, s, "canceled", func() ([]int64, error) { return nil, errors.New("must wait") })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	cancel()
	require.Error(t, <-done)
	require.Equal(t, []int64{3}, <-waiter)

	// A failure is reported and never kept.
	_, err = probe56(ctx, s, "failed", func() ([]int64, error) { return nil, errors.New("disk") })
	require.EqualError(t, err, "disk")
	v, err := probe56(ctx, s, "failed", func() ([]int64, error) { return []int64{4}, nil })
	require.NoError(t, err)
	require.Equal(t, []int64{4}, v)
	require.Empty(t, s.reuse.flights)
}

// TestReuseBound56 varies the request without limit: the size stays under the bound, the
// accounting stays exact and the entries in use survive.
func TestReuseBound56(t *testing.T) {
	s := mergeFixture(t)
	s.reuse.limit = 20_000
	ctx := s.ReuseReads(db.WithProfile(t.Context(), 1))
	var hot, calls atomic.Int64
	for i := range 300 {
		_, err := probe56(ctx, s, "hot", constant56(&hot, 1))
		require.NoError(t, err)
		_, err = probe56(ctx, s, fmt.Sprint(i), constant56(&calls, 2))
		require.NoError(t, err)
		total := 0
		for _, entry := range s.reuse.entries {
			total += entry.size
		}
		require.Equal(t, total, s.reuse.size)
		require.LessOrEqual(t, total, s.reuse.limit)
	}
	require.EqualValues(t, 1, hot.Load())
	require.EqualValues(t, 300, calls.Load())
	// A value larger than the whole bound is served but not kept.
	kept := len(s.reuse.entries)
	_, err := probe56(ctx, s, "huge", func() ([]int64, error) { return make([]int64, 10_000), nil })
	require.NoError(t, err)
	require.Len(t, s.reuse.entries, kept)
	// The next generation starts empty.
	execSQL(t, s, `UPDATE tracks SET duration=181 WHERE id=1`)
	_, err = probe56(s.ReuseReads(ctx), s, "hot", constant56(&hot, 1))
	require.NoError(t, err)
	require.Len(t, s.reuse.entries, 1)
}

// TestReuseReadersMatchDirectReads56 compares each public reader, cold, repeated and after the
// caller changed its copy, with the query behind it.
func TestReuseReadersMatchDirectReads56(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,client) VALUES(1,1,1768003200,'a'),(1,1,1768089600,'b'),(1,2,1768176000,'a')`)
	plain := db.WithProfile(t.Context(), 1)
	now := time.Unix(1768200000, 0)
	tf := db.Timeframe{Period: db.PeriodAllTime, To: now, Resolved: true, Timezone: time.UTC}
	page := db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: tf}
	start := time.Unix(1768003200, 0)
	check := func(name string, read func(context.Context) (any, error), spoil func(any)) {
		t.Helper()
		want, err := read(plain)
		require.NoError(t, err)
		before := len(s.reuse.entries)
		for range 3 {
			got, err := read(s.ReuseReads(plain))
			require.NoError(t, err)
			require.Equal(t, want, got, name)
			spoil(got)
		}
		require.Len(t, s.reuse.entries, before+1, name)
	}
	check("fingerprint", func(ctx context.Context) (any, error) { return s.GetListeningFingerprint(ctx, tf, true) },
		func(v any) { v.(db.ListeningFingerprint).ActiveDates[0] = time.Time{} })
	check("activity", func(ctx context.Context) (any, error) {
		return s.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: time.UTC, Step: db.StepDay})
	}, func(v any) { v.([]db.ListenActivityItem)[0].Listens = -1 })
	check("distribution", func(ctx context.Context) (any, error) {
		return s.GetListenDistribution(ctx, []db.ListenInterval{{From: start, To: start.Add(24 * time.Hour)}, {From: start.Add(24 * time.Hour), To: now}})
	}, func(v any) { v.([]db.ListenDistribution)[0].Listens = -1 })
	check("clients", func(ctx context.Context) (any, error) { return s.ClientDistribution(ctx, tf) },
		func(v any) { v.([]db.ClientCount)[0].Client = "spoiled" })
	check("artists", func(ctx context.Context) (any, error) { return s.GetTopArtistsPaginated(ctx, page) },
		func(v any) { v.(*db.PaginatedResponse[db.RankedItem[*models.Artist]]).Items[0].Item.Name = "spoiled" })
	check("albums", func(ctx context.Context) (any, error) { return s.GetTopAlbumsPaginated(ctx, page) },
		func(v any) {
			v.(*db.PaginatedResponse[db.RankedItem[*models.Album]]).Items[0].Item.Artists[0].Name = "spoiled"
		})
	check("tracks", func(ctx context.Context) (any, error) { return s.GetTopTracksPaginated(ctx, page) },
		func(v any) {
			v.(*db.PaginatedResponse[db.RankedItem[*models.Track]]).Items[0].Item.Artists[0].Name = "spoiled"
		})
	check("listens", func(ctx context.Context) (any, error) { return s.GetListensPaginated(ctx, page) },
		func(v any) { v.(*db.PaginatedResponse[*models.Listen]).Items[0].Track.Artists[0].Name = "spoiled" })
	// Filtered and later pages are never kept.
	before := len(s.reuse.entries)
	for _, opts := range []db.GetItemsOpts{{Page: 2, Limit: 5, Timeframe: tf}, {Page: 1, Limit: 5, ArtistID: 1, Timeframe: tf}, {Page: 1, Limit: 5, Offset: new(int), Timeframe: tf}} {
		_, err := s.GetTopTracksPaginated(s.ReuseReads(plain), opts)
		require.NoError(t, err)
	}
	require.Len(t, s.reuse.entries, before)
}
