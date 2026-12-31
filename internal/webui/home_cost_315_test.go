package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

// costStore315 counts and times period readers, not unrelated historical statistics queries.
type costStore315 struct {
	*sqlite.Sqlite
	now     time.Time
	mu      sync.Mutex // Home reads its sections together (#108).
	metrics map[string]costMetric315
}
type costMetric315 struct {
	Calls, Rows  int64
	Milliseconds float64
}

// record counts result rows consumed by each existing SQL reader.
func (s *costStore315) record(key string, rows int64, started time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.metrics[key]
	m.Calls++
	m.Rows += rows
	m.Milliseconds += float64(time.Since(started).Microseconds()) / 1000
	s.metrics[key] = m
}

// GetListeningFingerprint separates the personal aggregate from additional profile scans.
func (s *costStore315) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, discovery bool) (db.ListeningFingerprint, error) {
	start := time.Now()
	a, err := s.Sqlite.GetListeningFingerprint(ctx, tf, discovery)
	key := "personal"
	if db.ProfileID(ctx) != 1 {
		key = "peers"
	}
	s.record(key, a.Plays+a.Recordings+int64(a.Artists), start)
	return a, err
}

// GetListenActivity separates current and previous daily result rows.
func (s *costStore315) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	start := time.Now()
	a, err := s.Sqlite.GetListenActivity(ctx, o)
	if o.Timeframe != nil && o.Timeframe.Resolved {
		key := "current_activity"
		if o.Timeframe.To.Before(s.now.Add(-time.Hour)) {
			key = "previous_activity"
		}
		s.record(key, int64(len(a)), start)
	}
	return a, err
}

// ListListeningProfiles counts the exclusive radar population query.
func (s *costStore315) ListListeningProfiles(ctx context.Context) ([]models.ListeningProfile, error) {
	start := time.Now()
	a, err := s.Sqlite.ListListeningProfiles(ctx)
	s.record("profile_list", int64(len(a)), start)
	return a, err
}

// GetListenDistribution counts the current distribution shared by both KPI miniatures.
func (s *costStore315) GetListenDistribution(ctx context.Context, o []db.ListenInterval) ([]db.ListenDistribution, error) {
	start := time.Now()
	a, err := s.Sqlite.GetListenDistribution(ctx, o)
	s.record("distribution", int64(len(a)), start)
	return a, err
}

// CountTimeListened counts the previous minutes read, absent when comparisons or KPIs are hidden.
func (s *costStore315) CountTimeListened(ctx context.Context, tf db.Timeframe) (int64, error) {
	start := time.Now()
	a, err := s.Sqlite.CountTimeListened(ctx, tf)
	s.record("previous_minutes", 1, start)
	return a, err
}

// RankPositions counts each batch and the SQL group-count row, even for an empty baseline.
func (s *costStore315) RankPositions(ctx context.Context, kind string, o db.GetItemsOpts, ids []int32) (db.RankPositions, error) {
	start := time.Now()
	a, err := s.Sqlite.RankPositions(ctx, kind, o, ids)
	s.record("rank_"+kind, int64(len(a.Ranks)+1), start)
	return a, err
}

// TestHomeSyntheticCost315 is an opt-in reproducible measurement, kept out of ordinary CI latency.
// The same test runs unchanged on the parent commit to measure the baseline loader.
func TestHomeSyntheticCost315(t *testing.T) {
	output := os.Getenv("TUNETRAIL_HOME_COST315")
	if output == "" {
		t.Skip("opt-in synthetic database measurement")
	}
	type sample struct {
		Profiles, ListensPerProfile int
		Period, Visibility          string
		P50, P95                    float64
		Readers                     map[string]costMetric315
	}
	var results []sample
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, pcount := range []int{1, 2, 10, 20} {
		s := pageStore(t)
		if err := s.Exec("DELETE FROM listens; DELETE FROM listening_profiles WHERE id>1; DELETE FROM users WHERE id>1"); err != nil {
			t.Fatal(err)
		}
		for p := 2; p <= pcount; p++ {
			testfixtures.Profile(t, s, p, fmt.Sprintf("profile-%d", p), "Synthetic", 1)
		}
		n := 100000
		for p := 1; p <= pcount; p++ {
			q := fmt.Sprintf(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<%d)
    INSERT INTO listens(profile_id,track_id,listened_at,duration_played,event_id)
    SELECT %d,1,%d-i*600,180,'cost-%d-'||i FROM seq`, n, p, now.Unix(), p)
			if err := s.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		spy := &costStore315{Sqlite: s, now: now, metrics: map[string]costMetric315{}}
		h, err := NewHandler(spy, Options{Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		for _, period := range []string{"year", "all_time"} {
			for _, hidden := range []bool{false, true} {
				load := func() {
					off := ""
					if hidden {
						off = "quick_facts,hours,fingerprint,metadata,software,rediscovery,period_comparison,period_facts"
					}
					p := &LivePage{Page: Page{Profile: &Profile{ID: 1, Slug: "alpha"}, Period: period}, homeHidden: off, Errors: map[string]bool{}, Options: db.GetItemsOpts{Timeframe: db.Timeframe{Timezone: time.UTC}}}
					h.loadHome(db.WithProfile(t.Context(), 1), p)
					for key := range p.Errors {
						t.Errorf("unexpected %s failure", key)
					}
				}
				spy.metrics = map[string]costMetric315{}
				load() // Warm each loader and the existing historical caches once.
				var times []float64
				var metrics map[string]costMetric315
				for range 11 {
					spy.metrics = map[string]costMetric315{}
					started := time.Now()
					load()
					times = append(times, float64(time.Since(started).Microseconds())/1000)
					metrics = spy.metrics
				}
				sort.Float64s(times)
				visibility := "visible"
				if hidden {
					visibility = "hidden"
				}
				results = append(results, sample{Profiles: pcount, ListensPerProfile: n, Period: period, Visibility: visibility, P50: times[5], P95: times[10], Readers: metrics})
				t.Logf("profiles=%d rows=%d period=%s %s p50=%.2fms p95=%.2fms", pcount, pcount*n, period, visibility, times[5], times[10])
			}
		}
		s.Close(context.Background())
	}
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, data, 0600); err != nil {
		t.Fatal(err)
	}
}
