package webui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestNormalizeClient302 pins the conservative labels: trim, known case-insensitive
// canonical names, empty as not-informed, and everything else left untouched.
func TestNormalizeClient302(t *testing.T) {
	for _, tc := range []struct {
		raw         string
		label       string
		notInformed bool
	}{
		{"", "", true},
		{"   ", "", true},
		{"spotify", "Spotify", false},
		{" Spotify ", "Spotify", false},
		{"SPOTIFY", "Spotify", false},
		{"ſpotify", "Spotify", false},
		{"navidrome", "Navidrome", false},
		{"Navibeat", "Navibeat", false},
		{"LISTENBRAINZ", "ListenBrainz", false},
		// Protocol and origin paths are not app names and must never canonicalize.
		{"listenbrainz_api", "listenbrainz_api", false},
		{"submission_client", "submission_client", false},
		{"listenbrainz_import", "listenbrainz_import", false},
		// Unknown names keep their inner spaces and case; only the edges are trimmed.
		{"  web scrobbler 0.4 ", "web scrobbler 0.4", false},
		{"Amp", "Amp", false},
	} {
		label, notInformed := normalizeClient(tc.raw)
		if label != tc.label || notInformed != tc.notInformed {
			t.Fatalf("%q: got (%q,%v), want (%q,%v)", tc.raw, label, notInformed, tc.label, tc.notInformed)
		}
	}
}

// TestBuildSoftwareDistribution302 checks Top 5 plus Others and Not informed, the
// complete table, percentages before the cut and the absence of double counting.
func TestBuildSoftwareDistribution302(t *testing.T) {
	rows := []db.ClientCount{
		{Client: "spotify", Count: 618},
		{Client: "navidrome", Count: 289},
		{Client: "navibeat", Count: 154},
		{Client: "listenbrainz", Count: 91},
		{Client: "plexamp", Count: 43},
		{Client: "foobar2000", Count: 17},
		{Client: "MusicBee", Count: 11},
		{Client: "strawberry", Count: 9},
		{Client: "tauon", Count: 7},
		{Client: "poweramp", Count: 5},
		{Client: "audacious", Count: 4},
		{Client: "", Count: 36},
	}
	dist := buildSoftwareDistribution(rows)
	if dist.Total != 1284 {
		t.Fatalf("total: %d", dist.Total)
	}
	if len(dist.Slices) != 7 {
		t.Fatalf("slices: %d", len(dist.Slices))
	}
	want := []struct {
		class       string
		count       int64
		percent     float32
		othersNames int
		notInformed bool
	}{
		{"sw-c0", 618, 48.1, 0, false},
		{"sw-c1", 289, 22.5, 0, false},
		{"sw-c2", 154, 12.0, 0, false},
		{"sw-c3", 91, 7.1, 0, false},
		{"sw-c4", 43, 3.3, 0, false},
		{"sw-others", 53, 4.1, 6, false},
		{"sw-none", 36, 2.8, 0, true},
	}
	var sliceSum int64
	for i, s := range dist.Slices {
		sliceSum += s.Count
		if s.Class != want[i].class || s.Count != want[i].count || s.OthersNames != want[i].othersNames || s.NotInformed != want[i].notInformed {
			t.Fatalf("slice %d: %+v", i, s)
		}
		if got := fmt.Sprintf("%.1f", s.Percent); got != fmt.Sprintf("%.1f", want[i].percent) {
			t.Fatalf("slice %d percent: %s, want %.1f", i, got, want[i].percent)
		}
	}
	if sliceSum != dist.Total {
		t.Fatalf("slice sum %d != total %d (double counting)", sliceSum, dist.Total)
	}
	// The table keeps every distinct name and the not-informed row last, without an Others row.
	if len(dist.Table) != 12 {
		t.Fatalf("table rows: %d", len(dist.Table))
	}
	if dist.Table[len(dist.Table)-1].NotInformed != true {
		t.Fatal("not informed must stay the last table row")
	}
	var tableSum int64
	for _, row := range dist.Table {
		tableSum += row.Count
	}
	if tableSum != dist.Total {
		t.Fatalf("table sum %d != total %d", tableSum, dist.Total)
	}
}

// TestBuildSoftwareDistributionCaseVariants merges case and edge whitespace of known
// names and unknown case variants without merging other near-duplicates.
func TestBuildSoftwareDistributionCaseVariants(t *testing.T) {
	dist := buildSoftwareDistribution([]db.ClientCount{
		{Client: "spotify", Count: 5},
		{Client: " SPOTIFY ", Count: 5},
		{Client: "navidrome", Count: 4},
		{Client: "Navidrome", Count: 1},
		{Client: "foo", Count: 2},
		{Client: "FOO", Count: 2},
		{Client: "", Count: 3},
	})
	if dist.Total != 22 {
		t.Fatalf("total: %d", dist.Total)
	}
	if dist.Slices[0].Count != 10 || dist.Slices[0].Label != "Spotify" {
		t.Fatalf("merged spotify: %+v", dist.Slices[0])
	}
	var uninformed int64
	for _, s := range dist.Slices {
		if s.NotInformed {
			uninformed = s.Count
		}
	}
	if uninformed != 3 {
		t.Fatalf("not informed: %d", uninformed)
	}
	// Equal play counts choose the bytewise smaller spelling, independently of map order.
	counts := map[string]int64{}
	for _, row := range dist.Table {
		counts[row.Label] = row.Count
	}
	if counts["foo"] != 0 || counts["FOO"] != 4 {
		t.Fatalf("unknown case variants must merge: %v", counts)
	}
}

// TestBuildSoftwareDistributionThousands302 keeps seven bar slices and a complete
// table even with thousands of distinct client texts.
func TestBuildSoftwareDistributionThousands302(t *testing.T) {
	rows := make([]db.ClientCount, 0, 5001)
	for i := 0; i < 5000; i++ {
		rows = append(rows, db.ClientCount{Client: fmt.Sprintf("player-%04d", i), Count: 1})
	}
	rows = append(rows, db.ClientCount{Client: "spotify", Count: 10})
	dist := buildSoftwareDistribution(rows)
	if dist.Total != 5010 {
		t.Fatalf("total: %d", dist.Total)
	}
	if len(dist.Slices) != 6 {
		t.Fatalf("slices: %d", len(dist.Slices))
	}
	if dist.Slices[5].OthersNames != 4996 {
		t.Fatalf("others names: %d", dist.Slices[5].OthersNames)
	}
	if len(dist.Table) != 5001 {
		t.Fatalf("table rows: %d", len(dist.Table))
	}
}

// TestBuildSoftwareDistributionEmpty302 renders no slices and no table without a total.
func TestBuildSoftwareDistributionEmpty302(t *testing.T) {
	dist := buildSoftwareDistribution(nil)
	if dist.Total != 0 || len(dist.Slices) != 0 || len(dist.Table) != 0 {
		t.Fatalf("empty distribution: %+v", dist)
	}
	onlyUninformed := buildSoftwareDistribution([]db.ClientCount{{Client: "", Count: 128}})
	if len(onlyUninformed.Slices) != 1 || !onlyUninformed.Slices[0].NotInformed || onlyUninformed.Slices[0].Percent != 100 {
		t.Fatalf("only not informed: %+v", onlyUninformed.Slices)
	}
}

// softwareStore302 returns a fixed client breakdown without touching the database.
type softwareStore302 struct{ ReadStore }

func (softwareStore302) ClientDistribution(ctx context.Context, _ db.Timeframe) ([]db.ClientCount, error) {
	// Only the alpha profile (ID 1) has declared clients; every other profile is empty.
	if db.ProfileID(ctx) != 1 {
		return nil, nil
	}
	return []db.ClientCount{
		{Client: "spotify", Count: 618},
		{Client: "navidrome", Count: 289},
		{Client: "navibeat", Count: 154},
		{Client: "listenbrainz", Count: 91},
		{Client: "plexamp", Count: 43},
		{Client: "foobar2000", Count: 17},
		{Client: "x<script>alert(1)</script>y", Count: 11},
		{Client: "", Count: 36},
	}, nil
}

// TestSoftwareHome302 renders the stacked bar, the always-visible legend, the complete
// escaped table and the total row on the Home page, in the default (English) locale.
func TestSoftwareHome302(t *testing.T) {
	h, err := NewHandler(softwareStore302{pageStore(t)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha?period=all_time&tz=UTC").Body.String()
	for _, fragment := range []string{
		`<section class="software-informed">`,
		`Reported software`,
		`<svg class="sw-bar" viewBox="0 0 100 12"`,
		`class="sw-c0"`, `class="sw-c1"`, `class="sw-c4"`, `class="sw-others"`, `class="sw-none"`,
		`Others (2 names)`,
		`Not informed <span class="sw-sub">(no declared client)</span>`,
		// Fixture totals: 618+289+154+91+43+17+11+36 = 1259 (English grouping uses commas).
		`<strong>1,259</strong>`,
		`618 · 49.1%`,
		`36 · 2.9%`,
		`<summary>Values</summary>`,
		`<tfoot><tr><th scope="row">Total</th>`,
		`100.0%`,
		`not the open app or the media server`,
		// Unknown names are escaped text, never markup.
		`x&lt;script&gt;alert(1)&lt;/script&gt;y`,
	} {
		if !strings.Contains(body, fragment) {
			t.Fatal("missing", fragment)
		}
	}
	// The explanatory note is only visible after opening the values table.
	if note := strings.Index(body, "not the open app"); note < strings.Index(body, "sw-values") || note > strings.Index(body[strings.Index(body, "sw-values"):], "</details>")+strings.Index(body, "sw-values") {
		t.Fatal("the note must stay inside the collapsed values block")
	}
	if strings.Contains(body, `x<script>alert(1)</script>y`) {
		t.Fatal("unknown client name must be escaped")
	}
	if strings.Index(body, "software-informed") > strings.Index(body, `class="last-played"`) {
		t.Fatal("software section must stay before the recent listens")
	}
	// A profile without listens keeps the section and shows the empty message instead of a bar.
	empty := pageRequest(h, "/empty?period=all_time&tz=UTC").Body.String()
	if !strings.Contains(empty, "Nothing to show for this profile and period.") || strings.Contains(empty, `class="sw-bar"`) {
		t.Fatal("empty profile must keep the message without the bar")
	}
}

// TestSoftwareHome302Portuguese renders the localized title, legend and note in pt-BR.
func TestSoftwareHome302Portuguese(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(softwareStore302{pageStore(t)}, Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/alpha?period=all_time&tz=UTC", nil)
	req.Header.Set("Accept-Language", "pt-BR")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	for _, fragment := range []string{
		`Software informado`,
		`Outros (2 nomes)`,
		`Não informado <span class="sw-sub">(sem cliente declarado)</span>`,
		`618 · 49,1%`,
		`<summary>Valores</summary>`,
		`100,0%`,
		`não identifica o aplicativo aberto nem o servidor de mídia`,
		`Em Tudo, escutas sem data confiável ficam de fora.`,
	} {
		if !strings.Contains(body, fragment) {
			t.Fatal("missing", fragment)
		}
	}
}

// TestSoftwareCaseGrouping354 checks frequency by plays, stable ties, Unicode case
// folding and the Top 5 cut after grouping, while preserving other name differences.
func TestSoftwareCaseGrouping354(t *testing.T) {
	rows := []db.ClientCount{
		{Client: " Plexamp ", Count: 3}, {Client: "Plexamp", Count: 5}, {Client: "plexamp", Count: 7},
		{Client: "Σ", Count: 2}, {Client: "ς", Count: 3}, {Client: "σ", Count: 1},
		{Client: "ÉCHO", Count: 2}, {Client: "écho", Count: 2},
		{Client: "player 1", Count: 1}, {Client: "player  1", Count: 1},
		{Client: "player 2", Count: 1}, {Client: "  ", Count: 2},
	}
	want := buildSoftwareDistribution(rows)
	counts := map[string]int64{}
	for _, row := range want.Table {
		counts[row.Label] = row.Count
	}
	for label, count := range map[string]int64{"Plexamp": 15, "ς": 6, "ÉCHO": 4, "player 1": 1, "player  1": 1, "player 2": 1, "": 2} {
		if counts[label] != count {
			t.Fatalf("%q: got %v", label, counts)
		}
	}
	if len(want.Table) != 7 || want.Total != 30 || want.Slices[5].OthersNames != 1 || !want.Slices[6].NotInformed {
		t.Fatalf("grouping/cut: %+v", want)
	}
	// Reverse and rotate the input to catch frequency-by-row and order-dependent labels.
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	for range rows {
		rows = append(rows[1:], rows[0])
		if got := buildSoftwareDistribution(rows); !reflect.DeepEqual(got, want) {
			t.Fatalf("unstable result: %+v", got)
		}
	}
	// Six spellings become five names, removing a spurious Others slice.
	cut := buildSoftwareDistribution([]db.ClientCount{{Client: "A", Count: 1}, {Client: "a", Count: 1}, {Client: "B", Count: 1}, {Client: "C", Count: 1}, {Client: "D", Count: 1}, {Client: "E", Count: 1}})
	if len(cut.Slices) != 5 || cut.Total != 6 {
		t.Fatalf("cut before grouping: %+v", cut)
	}
}

// softwareCountStore354 supplies five, six or seven names with optional missing clients.
type softwareCountStore354 struct {
	ReadStore
	names   int
	missing bool
}

// ClientDistribution supplies deterministic counts for the localized rendering matrix.
func (s softwareCountStore354) ClientDistribution(context.Context, db.Timeframe) ([]db.ClientCount, error) {
	rows := []db.ClientCount{}
	for i := 0; i < s.names; i++ {
		rows = append(rows, db.ClientCount{Client: fmt.Sprintf("Player-%d", i), Count: int64(10 - i)})
	}
	if s.missing {
		rows = append(rows, db.ClientCount{Count: 2})
	}
	return rows, nil
}

// TestSoftwareLabels354 checks the same localized singular/plural in the legend,
// data-tip and aria-label, including the English fallback without a catalog.
func TestSoftwareLabels354(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"fallback", "en", "pt-BR"} {
		for _, names := range []int{5, 6, 7} {
			for _, missing := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/missing=%v", locale, names, missing), func(t *testing.T) {
					opts := Options{}
					if locale != "fallback" {
						opts.Languages = catalog
					}
					h, err := NewHandler(softwareCountStore354{pageStore(t), names, missing}, opts)
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest("GET", "/alpha?period=all_time&tz=UTC", nil)
					req.Header.Set("Accept-Language", locale)
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					body := w.Body.String()
					if names == 5 {
						if strings.Contains(body, `class="sw-others"`) {
							t.Fatal("unexpected Others")
						}
						return
					}
					label := "Others (1 name)"
					if names == 7 {
						label = "Others (2 names)"
					}
					if locale == "pt-BR" {
						label = "Outros (1 nome)"
						if names == 7 {
							label = "Outros (2 nomes)"
						}
					}
					if strings.Count(body, label) != 3 || !strings.Contains(body, `data-tip="`+label+` ·`) || !strings.Contains(body, `aria-label="`+label+` ·`) {
						t.Fatalf("legend/tooltip/aria label mismatch: %q", label)
					}
					slices := min(names, 6)
					if missing {
						slices++
					}
					if strings.Count(body, `class="sw-separator"`) != slices-1 {
						t.Fatal("missing boundaries")
					}
				})
			}
		}
	}
}
