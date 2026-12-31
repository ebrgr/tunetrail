package webui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
)

// homeReadSpy counts the reads that belong to a Home section the owner can hide.
type homeReadSpy struct {
	*sqlite.Sqlite
	mu        sync.Mutex // Home reads its sections together (#108).
	calls     map[string]int
	discovery []bool
}

func (s *homeReadSpy) count(read string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[read]++
}

func (s *homeReadSpy) ClientDistribution(ctx context.Context, tf db.Timeframe) ([]db.ClientCount, error) {
	s.count("software")
	return s.Sqlite.ClientDistribution(ctx, tf)
}

func (s *homeReadSpy) MetadataCharts(ctx context.Context, tf db.Timeframe) ([]db.MetadataChartRow, error) {
	s.count("metadata")
	return s.Sqlite.MetadataCharts(ctx, tf)
}

func (s *homeReadSpy) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, discovery bool) (db.ListeningFingerprint, error) {
	s.count("aggregate")
	s.mu.Lock()
	s.discovery = append(s.discovery, discovery)
	s.mu.Unlock()
	return s.Sqlite.GetListeningFingerprint(ctx, tf, discovery)
}

func (s *homeReadSpy) GetRediscovery(ctx context.Context, cutoff, now time.Time) (db.Rediscovery, error) {
	s.count("rediscovery")
	return s.Sqlite.GetRediscovery(ctx, cutoff, now)
}

// GetListenDistribution is read only by the quick facts.
func (s *homeReadSpy) GetListenDistribution(ctx context.Context, intervals []db.ListenInterval) ([]db.ListenDistribution, error) {
	s.count("quick")
	return s.Sqlite.GetListenDistribution(ctx, intervals)
}

// TestHomeHiddenSections359 checks that a hidden section is neither rendered nor queried, whoever
// asks, and that the other profiles keep their own Home.
func TestHomeHiddenSections359(t *testing.T) {
	s := pageStore(t)
	// Ten listens on two dated days: enough for the fingerprint and for a rediscovery read.
	for i := range 10 {
		q := fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,%d,'home-%d')`, 1768003200+i*43200, i)
		if err := s.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	spy := &homeReadSpy{Sqlite: s}
	h, err := NewHandler(spy, Options{})
	if err != nil {
		t.Fatal(err)
	}
	markers := map[string]string{
		models.HomeQuickFacts:  `class="home-kpis"`,
		models.HomeHours:       `<section class="listening-hours">`,
		models.HomeFingerprint: `<section class="home-fingerprint"`,
		models.HomeMetadata:    `<section class="metadata-graph">`,
		models.HomeSoftware:    `<section class="software-informed">`,
	}
	get := func(hidden, path string) string {
		t.Helper()
		if err := s.SetProfileHomeHidden(t.Context(), 1, hidden); err != nil {
			t.Fatal(err)
		}
		spy.calls, spy.discovery = map[string]int{}, nil
		w := pageRequest(h, path)
		if w.Code != 200 {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		return w.Body.String()
	}
	// graphs isolates the metadata sections, whose percentages must not depend on the quick facts.
	graphs := func(page string) string {
		from := strings.Index(page, `<section class="metadata-graph">`)
		to := strings.Index(page, `<section class="software-informed">`)
		if from < 0 || to < from {
			t.Fatal("metadata graphs missing")
		}
		return page[from:to]
	}

	full := get("", "/alpha?period=all_time")
	for key, marker := range markers {
		if !strings.Contains(full, marker) {
			t.Fatalf("%s missing from the complete Home", key)
		}
	}
	for _, read := range []string{"quick", "aggregate", "metadata", "software", "rediscovery"} {
		if spy.calls[read] == 0 {
			t.Fatalf("complete Home did not read %s", read)
		}
	}

	all := get(strings.Join(models.HomeSections, ","), "/alpha?period=all_time")
	for key, marker := range markers {
		if strings.Contains(all, marker) {
			t.Errorf("hidden %s still rendered", key)
		}
	}
	if len(spy.calls) != 0 {
		t.Errorf("hidden sections queried: %v", spy.calls)
	}
	if strings.Contains(all, "home-listening-pattern") || !strings.Contains(all, `class="last-played"`) {
		t.Error("wrong layout with every optional section hidden")
	}

	for _, tc := range []struct{ key, read string }{
		{models.HomeQuickFacts, "quick"}, {models.HomeMetadata, "metadata"},
		{models.HomeSoftware, "software"}, {models.HomeRediscovery, "rediscovery"},
	} {
		page := get(tc.key, "/alpha?period=all_time")
		if spy.calls[tc.read] != 0 || (markers[tc.key] != "" && strings.Contains(page, markers[tc.key])) {
			t.Errorf("%s hidden alone: %v", tc.key, spy.calls)
		}
		for key, marker := range markers {
			if key != tc.key && !strings.Contains(page, marker) {
				t.Errorf("hiding %s removed %s", tc.key, key)
			}
		}
	}

	for _, period := range []string{"all_time", "week"} {
		before := graphs(get("", "/alpha?period="+period))
		if after := graphs(get(models.HomeQuickFacts, "/alpha?period="+period)); after != before {
			t.Errorf("%s: metadata graphs changed without the quick facts", period)
		}
	}

	page := get(models.HomeHours, "/alpha?period=all_time")
	if strings.Contains(page, markers[models.HomeHours]) || !strings.Contains(page, markers[models.HomeFingerprint]) ||
		strings.Contains(page, "has-fingerprint") || len(spy.discovery) != 3 || !spy.discovery[0] {
		t.Error("hours hidden alone")
	}
	page = get(models.HomeFingerprint, "/alpha?period=all_time")
	if !strings.Contains(page, markers[models.HomeHours]) || strings.Contains(page, markers[models.HomeFingerprint]) ||
		len(spy.discovery) != 1 || spy.discovery[0] {
		t.Error("fingerprint hidden alone")
	}

	get(strings.Join(models.HomeSections, ","), "/alpha?period=all_time")
	if other := pageRequest(h, "/beta?period=all_time").Body.String(); !strings.Contains(other, markers[models.HomeQuickFacts]) {
		t.Error("another profile lost its sections")
	}
}
