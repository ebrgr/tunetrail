package webui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
)

// TestMetadataHomeGraphs checks coverage, SVG bars, decade bins and ordering before recent listens.
func TestMetadataHomeGraphs(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','test'); INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Fictional Rock','2026'),(1,1,101,'recording_year','1985','2026')`); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha?period=all_time&tz=UTC").Body.String()
	for _, text := range []string{"fictional rock", "1980s", "Based on 2 of 3 listens", "metadata-bar", `<ul class="card metadata-bars">`, `<summary>Values</summary>`, `rx="4"`} {
		if !strings.Contains(body, text) {
			t.Fatal("missing", text)
		}
	}
	if strings.Contains(body, "Before 1960") || strings.Contains(body, "2020s") {
		t.Fatal("empty home decades should be hidden")
	}
	if strings.Index(body, "metadata-graph") > strings.Index(body, `class="last-played"`) {
		t.Fatal("graphs after history")
	}
}

// rankedBars212 supplies ties, a small value and an empty bin in every metadata chart.
type rankedBars212 struct{ ReadStore }

// MetadataCharts returns unsorted dense-rank ties and enough distinct values to cap at the fourth legend step.
func (r rankedBars212) MetadataCharts(context.Context, db.Timeframe) ([]db.MetadataChartRow, error) {
	var rows []db.MetadataChartRow
	for _, kind := range []string{"genres", "decades", "countries"} {
		for i, count := range []int64{30, 100, 100, 30, 100, 20, 5, 1, 0} {
			label := fmt.Sprintf("category-%d", i)
			if kind == "decades" {
				label = []string{"Pre-1960", "1960s", "1970s", "1980s", "1990s", "2000s", "2010s", "2020s", "2030s"}[i]
			}
			rows = append(rows, db.MetadataChartRow{Chart: kind, Value: label, Count: count, Covered: 151})
		}
	}
	return rows, nil
}

// TestMetadataBarIntensity212 checks dense positions, ties and capped legend steps in home and all rankings.
func TestMetadataBarIntensity212(t *testing.T) {
	rows, _ := (rankedBars212{}).MetadataCharts(t.Context(), db.Timeframe{})
	p := &LivePage{Page: Page{Profile: &Profile{Slug: "fictional"}, Period: "all_time"}, Timezone: "UTC"}
	for _, kind := range []string{"genres", "decades", "countries"} {
		for _, ranking := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ranking=%v", kind, ranking), func(t *testing.T) {
				graph := buildMetadataGraph(p, kind, rows, 151, ranking)
				for _, bar := range graph.Bars {
					expected := map[int64]int{100: 1, 30: 2, 20: 3, 5: 4, 1: 4, 0: 4}[bar.Count]
					if bar.Level != expected {
						t.Fatalf("count %d: level %d, want %d", bar.Count, bar.Level, expected)
					}
				}
			})
		}
	}
	// A huge count gap still advances only one distinct position.
	small := buildMetadataGraph(p, "genres", []db.MetadataChartRow{{Chart: "genres", Value: "peak", Count: 100000}, {Chart: "genres", Value: "small", Count: 1}}, 100001, false)
	if small.Bars[1].Level != 2 {
		t.Fatal("small count skipped a position")
	}
	empty := buildMetadataGraph(p, "decades", nil, 0, true)
	for _, bar := range empty.Bars {
		if bar.Level != 4 || bar.Width != "0.000" {
			t.Fatal("invalid empty bar", bar)
		}
	}
	// Positions use the full result before pagination; home keeps its compact limit.
	var many []db.MetadataChartRow
	for i := 0; i < 12; i++ {
		many = append(many, db.MetadataChartRow{Chart: "genres", Value: fmt.Sprint(i), Count: 1, Covered: 12})
	}
	if len(buildMetadataGraph(p, "genres", many, 12, false).Bars) != 10 || len(buildMetadataGraph(p, "genres", many, 12, true).Bars) != 12 {
		t.Fatal("wrong home/ranking limit")
	}
}

// TestMetadataBarsInRankings212 keeps all categories on the same SVG and accessible Values contract as home.
func TestMetadataBarsInRankings212(t *testing.T) {
	h, err := NewHandler(rankedBars212{pageStore(t)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/alpha?period=all_time", "/alpha/chart/top/genres?period=all_time", "/alpha/chart/top/decades?period=all_time", "/alpha/chart/top/countries?period=all_time"} {
		body := pageRequest(h, path).Body.String()
		for _, fragment := range []string{`<svg class="metadata-bar" aria-hidden="true">`, `width="100%" height="100%" rx="4"`, `class="metadata-bar-fill activity-level-1"`, `class="metadata-bar-fill activity-level-2"`, `class="metadata-bar-fill activity-level-3"`, `class="metadata-bar-fill activity-level-4"`, `<summary>Values</summary>`} {
			if !strings.Contains(body, fragment) {
				t.Fatalf("%s missing %s", path, fragment)
			}
		}
		if strings.Contains(body, `viewBox="0 0 100 8"`) {
			t.Fatal("radius must not stretch with the bar")
		}
	}
}

// TestDecadeAlbumViews212 keeps empty decades only in rankings and uses the existing scoped 64px cover.
func TestDecadeAlbumViews212(t *testing.T) {
	s := pageStore(t)
	err := s.Exec(`INSERT INTO metadata_sources VALUES(101,'manual','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'recording_year','1985','2026'),(1,2,101,'recording_year','2021','2026')`)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/alpha?period=all_time&tz=UTC", "/alpha/chart/top/decades?period=all_time&tz=UTC"} {
		body := pageRequest(h, path).Body.String()
		for _, value := range []string{`class="metadata-decade-album"`, `width="64" height="64"`, `/64x64.webp`, `href="/alpha/album/1"`, `Shared Album`} {
			if !strings.Contains(body, value) {
				t.Fatal("album presentation missing", path, value)
			}
		}
		if strings.Contains(body, "Before 1960") != strings.Contains(path, "/chart/") {
			t.Fatal("wrong empty decade visibility", path)
		}
	}
	body := pageRequest(h, "/beta?period=all_time&tz=UTC").Body.String()
	if strings.Contains(body, `class="metadata-decade-album"`) {
		t.Fatal("another profile's metadata exposed")
	}
	empty := pageRequest(h, "/empty/chart/top/decades?period=all_time&tz=UTC").Body.String()
	// ISSUE-264: no listens is a message; populated rankings above still retain zero decades.
	if !strings.Contains(empty, "No listens in this interval.") || strings.Contains(empty, `class="card metadata-bars"`) {
		t.Fatal("empty ranking needs a no-listens message")
	}
}
