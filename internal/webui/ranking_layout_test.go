package webui

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
)

type rankingCount264 struct {
	*sqlite.Sqlite
	calls int
}

// GetTopTracksPaginated proves the first-place presentation reuses a single result.
func (s *rankingCount264) GetTopTracksPaginated(ctx context.Context, o db.GetItemsOpts) (*db.PaginatedResponse[db.RankedItem[*models.Track]], error) {
	s.calls++
	return s.Sqlite.GetTopTracksPaginated(ctx, o)
}

// TestRankingLayout264 covers server-rendered disclosure, pagination, isolation and leader reuse.
func TestRankingLayout264(t *testing.T) {
	s := pageStore(t)
	counter := &rankingCount264{Sqlite: s}
	h, err := NewHandler(counter, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query        string
		leader, open bool
		pagers       int
	}{
		{"", true, false, 1},
		{"?limit=1", true, true, 2},
		{"?limit=1&page=2", false, true, 2},
		{"?limit=1&page=99", false, true, 2},
		{"?year=2020", false, true, 1},
	} {
		before := counter.calls
		w := pageRequest(h, "/alpha/chart/top/tracks"+tc.query)
		body := w.Body.String()
		if w.Code != 200 || counter.calls != before+1 {
			t.Fatalf("%s status=%d queries=%d", tc.query, w.Code, counter.calls-before)
		}
		if strings.Contains(body, `class="card ranking-leader"`) != tc.leader || strings.Contains(body, `class="ranking-filters" open`) != tc.open || strings.Count(body, `class="pagination"`) != tc.pagers {
			t.Fatalf("wrong layout for %s", tc.query)
		}
		if tc.leader && strings.Count(body, `data-rank="1"`) != 1 {
			t.Fatal("leader duplicated")
		}
	}
	for _, kind := range []string{"artists", "albums", "tracks", "genres", "decades", "countries"} {
		path := "/empty/chart/top/" + kind
		w := pageRequest(h, path)
		if w.Code != 200 || strings.Contains(w.Body.String(), `class="card ranking-leader"`) || strings.Contains(w.Body.String(), `class="card metadata-bars"`) {
			t.Fatal("empty ranking fabricated results", kind)
		}
		if err := s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=3`); err != nil {
			t.Fatal(err)
		}
		w = pageRequest(h, path)
		if w.Code != 404 || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("private ranking exposed", kind)
		}
		if err := s.Exec(`UPDATE listening_profiles SET require_login=0 WHERE id=3`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRankingTabs264 preserves supported filters and removes only destination-incompatible ones.
func TestRankingTabs264(t *testing.T) {
	p := LivePage{Page: Page{Profile: &Profile{Slug: "alpha"}}, Section: "chart/top/tracks", Params: url.Values{
		"period": {"all_time"}, "tz": {"America/Sao_Paulo"}, "year": {"2024"}, "month": {"5"}, "week": {"20"}, "limit": {"1"}, "page": {"2"}, "artist_id": {"1"}, "album_id": {"1"}, "group_by": {"release"},
	}}
	for _, tab := range p.RankingTabs() {
		u, err := url.Parse(tab.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		for _, key := range []string{"period", "tz", "year", "month", "week", "limit"} {
			if q.Get(key) != p.Params.Get(key) {
				t.Fatal("lost filter", tab.URL, key)
			}
		}
		if q.Get("page") != "" || tab.Current != strings.HasSuffix(u.Path, "/tracks") {
			t.Fatal("wrong current/page", tab.URL)
		}
		if !strings.HasSuffix(u.Path, "/tracks") && (q.Get("group_by") != "" || q.Get("album_id") != "") {
			t.Fatal("invalid destination", tab.URL)
		}
	}
	if p.Params.Get("page") != "2" {
		t.Fatal("mutated source query")
	}
}

// TestRankingScale264 is an opt-in handler budget check with exactly 300,000 fictional listens.
func TestRankingScale264(t *testing.T) {
	if os.Getenv("TUNETRAIL_RANKING_SCALE") != "1" {
		t.Skip("set TUNETRAIL_RANKING_SCALE=1 for the 300k measurement")
	}
	s := pageStore(t)
	if err := s.Exec(`DELETE FROM listens;
WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<300000)
INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,1,1700000000+x FROM n;
INSERT INTO metadata_sources VALUES(101,'manual','fixture');
INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'recording_year','1985','2026'),(1,1,101,'genre','Fictional Rock','2026');
INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'artist_origin_country','BR','2026');`); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"artists", "albums", "tracks", "genres", "decades", "countries"} {
		for run := 1; run <= 3; run++ {
			start := time.Now()
			w := pageRequest(h, "/alpha/chart/top/"+kind+"?period=all_time&tz=UTC")
			elapsed := time.Since(start)
			t.Logf("%s run=%d status=%d duration=%s", kind, run, w.Code, elapsed)
			if w.Code != 200 || elapsed > time.Second {
				t.Fatalf("ranking budget exceeded: %s", kind)
			}
		}
	}
}
