package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// gatedStore108 calls gate before each read of Home and returns its error instead of reading.
type gatedStore108 struct {
	*sqlite.Sqlite
	gate func(ctx context.Context, read string) error
}

func gated108[T any](ctx context.Context, s *gatedStore108, name string, read func() (T, error)) (T, error) {
	if err := s.gate(ctx, name); err != nil {
		var none T
		return none, err
	}
	return read()
}

func (s *gatedStore108) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	name := "grid"
	if o.Timeframe != nil {
		name = "activity"
		if o.Timeframe.To.Before(time.Now().Add(-time.Hour)) {
			name = "previous activity"
		}
	}
	return gated108(ctx, s, name, func() ([]db.ListenActivityItem, error) { return s.Sqlite.GetListenActivity(ctx, o) })
}

func (s *gatedStore108) GetListenDistribution(ctx context.Context, o []db.ListenInterval) ([]db.ListenDistribution, error) {
	return gated108(ctx, s, "distribution", func() ([]db.ListenDistribution, error) { return s.Sqlite.GetListenDistribution(ctx, o) })
}

func (s *gatedStore108) MetadataCharts(ctx context.Context, tf db.Timeframe) ([]db.MetadataChartRow, error) {
	return gated108(ctx, s, "metadata", func() ([]db.MetadataChartRow, error) { return s.Sqlite.MetadataCharts(ctx, tf) })
}

func (s *gatedStore108) ClientDistribution(ctx context.Context, tf db.Timeframe) ([]db.ClientCount, error) {
	return gated108(ctx, s, "clients", func() ([]db.ClientCount, error) { return s.Sqlite.ClientDistribution(ctx, tf) })
}

func (s *gatedStore108) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, discovery bool) (db.ListeningFingerprint, error) {
	name := "fingerprint"
	if db.ProfileID(ctx) != 1 {
		name = "reference"
	}
	return gated108(ctx, s, name, func() (db.ListeningFingerprint, error) { return s.Sqlite.GetListeningFingerprint(ctx, tf, discovery) })
}

func (s *gatedStore108) ReadHistoricalStats(ctx context.Context, zone *time.Location, now time.Time) (db.HistoricalStats, error) {
	return gated108(ctx, s, "stats", func() (db.HistoricalStats, error) { return s.Sqlite.ReadHistoricalStats(ctx, zone, now) })
}

func (s *gatedStore108) ProfileAwards(ctx context.Context, zone *time.Location, now time.Time, count int64, rules []db.AchievementRule) ([]db.ProfileAward, error) {
	return gated108(ctx, s, "awards", func() ([]db.ProfileAward, error) { return s.Sqlite.ProfileAwards(ctx, zone, now, count, rules) })
}

func (s *gatedStore108) GetRediscovery(ctx context.Context, cutoff, now time.Time) (db.Rediscovery, error) {
	return gated108(ctx, s, "rediscovery", func() (db.Rediscovery, error) { return s.Sqlite.GetRediscovery(ctx, cutoff, now) })
}

func (s *gatedStore108) GetTopArtistsPaginated(ctx context.Context, o db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Artist]], error) {
	return gated108(ctx, s, "artists", func() (*db.PaginatedResponse[db.RankedItem[*models.Artist]], error) {
		return s.Sqlite.GetTopArtistsPaginated(ctx, o)
	})
}

func (s *gatedStore108) GetTopAlbumsPaginated(ctx context.Context, o db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Album]], error) {
	return gated108(ctx, s, "albums", func() (*db.PaginatedResponse[db.RankedItem[*models.Album]], error) {
		return s.Sqlite.GetTopAlbumsPaginated(ctx, o)
	})
}

func (s *gatedStore108) GetTopTracksPaginated(ctx context.Context, o db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Track]], error) {
	return gated108(ctx, s, "tracks", func() (*db.PaginatedResponse[db.RankedItem[*models.Track]], error) {
		return s.Sqlite.GetTopTracksPaginated(ctx, o)
	})
}

func (s *gatedStore108) RankPositions(ctx context.Context, kind string, o db.GetItemsOpts, ids []int32) (db.RankPositions, error) {
	return gated108(ctx, s, "positions", func() (db.RankPositions, error) { return s.Sqlite.RankPositions(ctx, kind, o, ids) })
}

func (s *gatedStore108) GetListensPaginated(ctx context.Context, o db.GetItemsOpts) (*db.PaginatedResponse[*models.Listen], error) {
	return gated108(ctx, s, "listens", func() (*db.PaginatedResponse[*models.Listen], error) { return s.Sqlite.GetListensPaginated(ctx, o) })
}

func home108(t *testing.T, gate func(ctx context.Context, read string) error) *Pages {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	h, err := NewHandler(&gatedStore108{pageStore(t), gate}, Options{Now: func() time.Time { return now }})
	require.NoError(t, err)
	return h
}

func livePage108(period string) *LivePage {
	return &LivePage{Page: Page{Profile: &Profile{ID: 1, Slug: "alpha"}, Period: period}, Errors: map[string]bool{},
		Options: db.GetItemsOpts{Timeframe: db.Timeframe{Timezone: time.UTC}}}
}

// load108 returns the page and its log lines without their times.
func load108(period string, load func(context.Context, *LivePage)) (*LivePage, string) {
	var log bytes.Buffer
	p := livePage108(period)
	load(db.WithProfile(logger.NewContext(logger.New(&log, zerolog.DebugLevel)), 1), p)
	return p, regexp.MustCompile(`"time":[^,}]+`).ReplaceAllString(log.String(), "")
}

// TestHomeSectionsMatchSequence108 requires the page and the log of parallel sections to equal those
// of a Home without helpers, with every read working, with each one failing and with all failing.
func TestHomeSectionsMatchSequence108(t *testing.T) {
	var failing atomic.Value
	var reached sync.Map
	gate := func(_ context.Context, read string) error {
		reached.Store(read, true)
		if failed := failing.Load().(string); failed == read || failed == "all" {
			return fmt.Errorf("%s is broken", read)
		}
		// Long enough for the helpers to take part.
		time.Sleep(homeHelperDelay / 5)
		return nil
	}
	h := home108(t, gate)
	// Rediscovery needs ten listens.
	require.NoError(t, h.store.(*gatedStore108).Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<30)
		INSERT INTO listens(profile_id,track_id,listened_at,client) SELECT 1,1+i%2,unixepoch()-i*43200,'one' FROM n`))
	alone, err := NewHandler(h.store, h.options)
	require.NoError(t, err)
	alone.homesLoading.Store(1) // Another Home keeps the helpers out.
	reads := []string{"", "activity", "previous activity", "distribution", "metadata", "clients", "fingerprint", "reference", "stats",
		"awards", "rediscovery", "grid", "artists", "albums", "tracks", "positions", "listens", "all"}
	for _, period := range []string{"week", "all_time"} {
		for _, read := range reads {
			t.Run(period+" "+read, func(t *testing.T) {
				failing.Store(read)
				want, wantLog := load108(period, alone.loadHome)
				got, gotLog := load108(period, h.loadHome)
				require.Equal(t, want, got)
				require.Equal(t, wantLog, gotLog)
				if read == "" {
					require.Empty(t, got.Errors)
					require.Empty(t, gotLog)
				} else if period == "week" {
					require.Contains(t, gotLog, "is broken")
				}
			})
		}
	}
	for _, read := range reads[1 : len(reads)-1] {
		_, ok := reached.Load(read)
		require.True(t, ok, "%s was never read", read)
	}
}

// TestHomeReadsAreLimited108 holds the reads of several requests: one uses three goroutines, and
// each further one adds only its own.
func TestHomeReadsAreLimited108(t *testing.T) {
	const requests = 4
	var running atomic.Int32
	release := make(chan struct{})
	h := home108(t, func(_ context.Context, read string) error {
		if read == "activity" { // Read before the sections start.
			return nil
		}
		running.Add(1)
		defer running.Add(-1)
		<-release
		return nil
	})
	var done sync.WaitGroup
	for n := range requests {
		done.Go(func() { h.loadHome(db.WithProfile(t.Context(), 1), livePage108("week")) })
		want := int32(homeReaders + n)
		require.Eventually(t, func() bool { return running.Load() == want }, 10*time.Second, time.Millisecond)
	}
	// Nothing else may start while they wait.
	time.Sleep(2 * homeHelperDelay)
	require.EqualValues(t, requests+homeReaders-1, running.Load())
	close(release)
	done.Wait()
	require.Zero(t, running.Load())
	require.Zero(t, h.homesLoading.Load())
}

// TestHomeHelpersWaitForSlowPages108 starts no helper for a page that finishes within the delay, and
// shares the sections of a slower one between three goroutines.
func TestHomeHelpersWaitForSlowPages108(t *testing.T) {
	for _, tc := range []struct {
		section, total time.Duration
		readers        int
	}{
		{homeHelperDelay / 10, 9 * homeHelperDelay / 10, 1},
		{time.Second, 3*time.Second + homeHelperDelay, homeReaders},
	} {
		synctest.Test(t, func(t *testing.T) {
			h := &Pages{}
			var mu sync.Mutex
			ran := map[int]int{}
			var running, readers int
			start := time.Now()
			h.runHome(t.Context(), 9, func(i int) {
				mu.Lock()
				running++
				readers = max(readers, running)
				mu.Unlock()
				time.Sleep(tc.section)
				mu.Lock()
				defer mu.Unlock()
				running--
				ran[i]++
			})
			require.Equal(t, tc.total, time.Since(start))
			require.Len(t, ran, 9)
			for i, times := range ran {
				require.Equal(t, 1, times, i)
			}
			require.Equal(t, tc.readers, readers)
			require.Zero(t, h.homesLoading.Load())
		})
	}
}

// TestHomeHelpersGiveWay108 requires the helpers to leave when a second Home arrives, and none to
// start while two are loading.
func TestHomeHelpersGiveWay108(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Pages{}
		var running atomic.Int32
		section := func(int) {
			running.Add(1)
			defer running.Add(-1)
			time.Sleep(time.Second)
		}
		var done sync.WaitGroup
		done.Go(func() { h.runHome(t.Context(), 30, section) })
		time.Sleep(1500 * time.Millisecond)
		require.EqualValues(t, homeReaders, running.Load())
		done.Go(func() { h.runHome(t.Context(), 5, section) })
		time.Sleep(time.Second)
		require.EqualValues(t, 2, running.Load())
		done.Wait()
		require.Zero(t, h.homesLoading.Load())
	})
}

// TestHomeCancelStopsReads108 cancels a request during its reads: it returns only after all of its
// goroutines have ended, and every section reports the cancellation.
func TestHomeCancelStopsReads108(t *testing.T) {
	ctx, cancel := context.WithCancel(db.WithProfile(logger.NewContext(logger.New(&bytes.Buffer{}, zerolog.DebugLevel)), 1))
	defer cancel()
	var running, finished atomic.Int32
	h := home108(t, func(ctx context.Context, read string) error {
		if read == "activity" {
			return nil
		}
		if running.Add(1) == homeReaders {
			cancel()
		}
		defer finished.Add(1)
		<-ctx.Done()
		return ctx.Err()
	})
	p := livePage108("week")
	h.loadHome(ctx, p)
	require.Equal(t, running.Load(), finished.Load())
	require.Zero(t, h.homesLoading.Load())
	for _, key := range []string{"kpis", "metadata", "software", "hours", "stats", "activity", "artists", "albums", "tracks", "listens"} {
		require.True(t, p.Errors[key], key)
	}
}

// TestHomePanicReachesRequest108 requires a panic in any section to be raised on the goroutine of the
// request, where the server recovers it, and the next request to work.
func TestHomePanicReachesRequest108(t *testing.T) {
	var broken atomic.Value
	reason := errors.New("broken section")
	h := home108(t, func(_ context.Context, read string) error {
		if broken.Load() == read {
			panic(reason)
		}
		return nil
	})
	for _, read := range []string{"distribution", "metadata", "stats", "listens"} {
		broken.Store(read)
		func() {
			defer func() { require.Equal(t, reason, recover(), read) }()
			load108("week", h.loadHome)
		}()
		require.Zero(t, h.homesLoading.Load())
		broken.Store("")
		p, _ := load108("week", h.loadHome)
		require.Empty(t, p.Errors)
	}
}
