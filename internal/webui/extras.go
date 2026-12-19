package webui

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/card"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/extras"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

// ISSUE-367: the genre flow, the phases of obsession and the origins map. The rules live
// in internal/extras; this file reads the store, localizes and shapes the same series
// for the HTML pages (server SVG or plain HTML, no JavaScript) and for the Rewind cards.

// extrasStore is the optional reader of the dated genre and artist rows.
type extrasStore interface {
	RewindGenreListens(context.Context, db.Timeframe) (*db.GenreListens, error)
	RewindArtistListens(context.Context, db.Timeframe) ([]db.ArtistListen, error)
}

type metadataChartsStore interface {
	MetadataCharts(context.Context, db.Timeframe) ([]db.MetadataChartRow, error)
}

// SVG plot size of the genre flow on the genres page.
const flowWidth, flowHeight = 1000.0, 320.0

// GenreFlowView is the streamgraph of /chart/top/genres; Reason replaces it when the
// period has too little data.
type GenreFlowView struct {
	Reason string
	Desc   string
	Bands  []FlowBand
	Ticks  []FlowTick
	Months []string  // table header
	Rows   []FlowRow // table body, one row per family
	Legend []FlowRow // Label + Share only
}

type FlowBand struct {
	D     string
	Color int
	Label string
}

type FlowTick struct {
	X     float64
	Label string
}

type FlowRow struct {
	Label, Share string
	Color        int
	Values       []string
}

// ObsessionsView is the page /{slug}/obsessions.
type ObsessionsView struct {
	Reason  string
	Rule    string
	Longest string
	Rows    []ObsessionRow
	Ticks   []ObsessionTick
}

type ObsessionRow struct {
	Name   string
	Blocks []ObsessionBlock
}

type ObsessionBlock struct {
	Left, Width float64 // percent of the track
	Strong      bool    // at least half of the listens of its span
	Label       string  // visible text (period and plays)
	Title       string
}

type ObsessionTick struct {
	Left  float64
	Label string
}

// OriginsView is the tile map of /chart/top/countries.
type OriginsView struct {
	Reason   string
	Desc     string
	Size     int // viewBox width; height follows the grid
	Height   int
	Tiles    []OriginTile
	Unmapped string
}

type OriginTile struct {
	X, Y    int
	Opacity string // empty: a country without plays
	Title   string
}

func familyLabel(locale *i18n.View, key string) string {
	fallback := map[string]string{"brazilian": "Brazilian", "hiphop": "Hip-hop", "jazz": "Jazz, soul & blues", "electronic": "Electronic",
		"metal": "Metal", "rock": "Rock", "pop": "Pop", "folk": "Folk & country", "latin": "Latin & Caribbean", "classical": "Classical",
		extras.Other: "Other"}[key]
	return translated(locale, "extras.family."+key, fallback)
}

// resolvedRange fixes the bounds of a timeframe at now, as the rankings do.
func resolvedRange(tf db.Timeframe, now time.Time) (db.Timeframe, time.Time, time.Time) {
	from, to := db.TimeframeToTimeRangeAt(tf, now)
	tf.From, tf.To, tf.Resolved = from, to, true
	if to.IsZero() || to.After(now) {
		to = now
	}
	return tf, from, to
}

func percent(locale *i18n.View, share float64) string {
	return locale.Number(int(math.Round(share*100))) + "%"
}

// tickLabel names a bucket: short month (with the year on January and on the first
// bucket), the start day of a week, or the year.
func tickLabel(locale *i18n.View, unit extras.Unit, b extras.Bucket, first bool) string {
	switch unit {
	case extras.Week:
		return fmt.Sprintf("%d %s", b.Start.Day(), locale.Month(b.Start.Month(), true))
	case extras.Year:
		return fmt.Sprint(b.Start.Year())
	}
	label := locale.Month(b.Start.Month(), true)
	if first || b.Start.Month() == time.January {
		label += fmt.Sprintf(" %02d", b.Start.Year()%100)
	}
	return label
}

func bucketLabels(locale *i18n.View, unit extras.Unit, buckets []extras.Bucket) []string {
	out := make([]string, len(buckets))
	for i, b := range buckets {
		out[i] = tickLabel(locale, unit, b, i == 0)
	}
	return out
}

// sparse keeps at most max labels, evenly spaced, so the axis never overlaps.
func sparse(labels []string, limit int) []string {
	out := make([]string, len(labels))
	step := max(1, int(math.Ceil(float64(len(labels))/float64(limit))))
	for i := 0; i < len(labels); i += step {
		out[i] = labels[i]
	}
	return out
}

// readGenreFlow reads and groups the genre flow of a timeframe.
func (h *Pages) readGenreFlow(ctx context.Context, tf db.Timeframe, now time.Time) (extras.Flow, error) {
	store, ok := h.store.(extrasStore)
	if !ok {
		return extras.Flow{}, fmt.Errorf("genre flow store unavailable")
	}
	tf, from, to := resolvedRange(tf, now)
	rows, err := store.RewindGenreListens(ctx, tf)
	if err != nil {
		return extras.Flow{}, err
	}
	return extras.GenreFlow(rows, from, to, tf.Timezone), nil
}

// flowReason explains, with the real numbers, why a flow is not drawn.
func flowReason(locale *i18n.View, f extras.Flow) string {
	if f.Total == 0 || f.Coverage < extras.MinCoverage {
		return formatted(locale, "extras.flow.coverage", "Only {{.Share}} of the {{.Total}} plays of this period have a genre; the flow needs 30%.",
			map[string]any{"Share": percent(locale, f.Coverage), "Total": locale.Number(f.Total)})
	}
	return formatted(locale, "extras.flow.months", "The flow needs genres in at least 3 months; this period has {{.Count}}.",
		map[string]any{"Count": f.Points})
}

func flowSummary(locale *i18n.View, f extras.Flow) string {
	parts := []string{}
	for _, s := range f.Series {
		parts = append(parts, familyLabel(locale, s.Key)+" "+percent(locale, s.Total/f.Covered))
	}
	return formatted(locale, "extras.flow.desc", "Genre families by month, {{.From}} to {{.To}}: {{.List}}. {{.Share}} of the plays have a genre.",
		map[string]any{"From": tickLabel(locale, f.Unit, f.Buckets[0], true), "To": tickLabel(locale, f.Unit, f.Buckets[len(f.Buckets)-1], true), "List": strings.Join(parts, ", "), "Share": percent(locale, f.Coverage)})
}

// genreFlowView draws the flow as SVG paths: smooth edges between bucket centres.
func genreFlowView(locale *i18n.View, f extras.Flow) *GenreFlowView {
	if !f.Enough() {
		return &GenreFlowView{Reason: flowReason(locale, f)}
	}
	labels := bucketLabels(locale, f.Unit, f.Buckets)
	v := &GenreFlowView{Desc: flowSummary(locale, f), Months: labels}
	n := len(f.Buckets)
	step := flowWidth / float64(n)
	x := func(j int) float64 { return step * (float64(j) + 0.5) }
	edge := func(b *strings.Builder, vals []float64, reverse bool) {
		for k := range n {
			j := k
			if reverse {
				j = n - 1 - k
			}
			y := vals[j] * flowHeight
			if k == 0 {
				end := 0.0
				if reverse {
					end = flowWidth
				}
				if reverse {
					fmt.Fprintf(b, "L%.1f %.1f L%.1f %.1f", end, y, x(j), y)
				} else {
					fmt.Fprintf(b, "M%.1f %.1f L%.1f %.1f", end, y, x(j), y)
				}
				continue
			}
			prev := j - 1
			if reverse {
				prev = j + 1
			}
			mx, py := (x(prev)+x(j))/2, vals[prev]*flowHeight
			fmt.Fprintf(b, " C%.1f %.1f %.1f %.1f %.1f %.1f", mx, py, mx, y, x(j), y)
		}
	}
	for _, band := range extras.Layout(f.Series) {
		var b strings.Builder
		edge(&b, band.Upper, false)
		// Flat to the right border, then back along the lower edge.
		fmt.Fprintf(&b, " L%.1f %.1f ", flowWidth, band.Upper[n-1]*flowHeight)
		edge(&b, band.Lower, true)
		fmt.Fprintf(&b, " L0 %.1f Z", band.Lower[0]*flowHeight)
		s := f.Series[band.Index]
		v.Bands = append(v.Bands, FlowBand{D: b.String(), Color: band.Index, Label: familyLabel(locale, s.Key)})
	}
	for i, label := range sparse(labels, 12) {
		if label != "" {
			v.Ticks = append(v.Ticks, FlowTick{X: x(i), Label: label})
		}
	}
	for i, s := range f.Series {
		row := FlowRow{Label: familyLabel(locale, s.Key), Share: percent(locale, s.Total/f.Covered), Color: i}
		for _, value := range s.Values {
			row.Values = append(row.Values, locale.Decimal(value))
		}
		v.Rows = append(v.Rows, row)
	}
	v.Legend = v.Rows
	return v
}

// genreFlowExtra shapes the same flow for the card.
func genreFlowExtra(locale *i18n.View, f extras.Flow) (*card.Extra, string) {
	labels := bucketLabels(locale, f.Unit, f.Buckets)
	e := &card.Extra{Ticks: sparse(labels, 6)}
	for _, band := range extras.Layout(f.Series) {
		e.Bands = append(e.Bands, card.Band{Color: band.Index, Upper: band.Upper, Lower: band.Lower})
	}
	for _, s := range f.Series {
		e.Legend = append(e.Legend, card.Item{Name: familyLabel(locale, s.Key), Count: percent(locale, s.Total/f.Covered)})
	}
	e.Note = formatted(locale, "extras.flow.note", "{{.Share}} of the plays have a genre; each play is split among its genres.",
		map[string]any{"Share": percent(locale, f.Coverage)})
	return e, flowSummary(locale, f)
}

// readPhases reads and applies the phase rule over a timeframe.
func (h *Pages) readPhases(ctx context.Context, tf db.Timeframe, now time.Time) (extras.Phases, error) {
	store, ok := h.store.(extrasStore)
	if !ok {
		return extras.Phases{}, fmt.Errorf("phases store unavailable")
	}
	tf, from, to := resolvedRange(tf, now)
	rows, err := store.RewindArtistListens(ctx, tf)
	if err != nil {
		return extras.Phases{}, err
	}
	return extras.FindPhases(rows, from, to, tf.Timezone), nil
}

func phasesReason(locale *i18n.View, p extras.Phases) string {
	if p.Points < extras.MinPoints {
		return formatted(locale, "extras.phases.points", "Phases need listens in at least 3 periods; this one has {{.Count}}.", map[string]any{"Count": p.Points})
	}
	return formatted(locale, "extras.phases.none", "No artist stood out in this period: none kept 15% of the plays for two periods in a row, or 30% in one ({{.Total}} plays in all).",
		map[string]any{"Total": locale.Number(p.Total)})
}

func phaseSpan(locale *i18n.View, p extras.Phases, ph extras.Phase) string {
	from := tickLabel(locale, p.Unit, p.Buckets[ph.From], true)
	if ph.Length() == 1 {
		return from
	}
	return from + "–" + tickLabel(locale, p.Unit, p.Buckets[ph.To], true)
}

func longestLine(locale *i18n.View, p extras.Phases) string {
	ph, ok := p.Longest()
	if !ok {
		return ""
	}
	return formatted(locale, "extras.phases.longest", "Longest phase: {{.Artist}}, {{.Span}} ({{.Plays}}).",
		map[string]any{"Artist": ph.Artist, "Span": phaseSpan(locale, p, ph), "Plays": playCount(locale, ph.Plays)})
}

func phasesSummary(locale *i18n.View, p extras.Phases) string {
	parts := []string{}
	for _, ph := range p.Phases {
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", ph.Artist, phaseSpan(locale, p, ph), playCount(locale, ph.Plays)))
	}
	return formatted(locale, "extras.phases.desc", "Phases of obsession: {{.List}}.", map[string]any{"List": strings.Join(parts, "; ")})
}

func phaseRule(locale *i18n.View) string {
	return translated(locale, "extras.phases.rule",
		"A phase is a run of periods in which an artist has at least 15% of the plays (and 2% of the whole period), allowing one quiet period in between; a single period counts at 30%.")
}

func obsessionsView(locale *i18n.View, p extras.Phases) *ObsessionsView {
	v := &ObsessionsView{Rule: phaseRule(locale)}
	if !p.Enough() {
		v.Reason = phasesReason(locale, p)
		return v
	}
	n := float64(len(p.Buckets))
	for _, row := range p.Rows() {
		r := ObsessionRow{Name: row[0].Artist}
		for _, ph := range row {
			span := phaseSpan(locale, p, ph)
			r.Blocks = append(r.Blocks, ObsessionBlock{Left: 100 * float64(ph.From) / n, Width: 100 * float64(ph.Length()) / n,
				Strong: ph.Share >= 0.5, Label: span, Title: fmt.Sprintf("%s · %s · %s", ph.Artist, span, playCount(locale, ph.Plays))})
		}
		v.Rows = append(v.Rows, r)
	}
	for i, label := range sparse(bucketLabels(locale, p.Unit, p.Buckets), 12) {
		if label != "" {
			v.Ticks = append(v.Ticks, ObsessionTick{Left: 100 * (float64(i) + 0.5) / n, Label: label})
		}
	}
	v.Longest = longestLine(locale, p)
	return v
}

func phasesExtra(locale *i18n.View, p extras.Phases) (*card.Extra, string) {
	n := float64(len(p.Buckets))
	e := &card.Extra{Ticks: sparse(bucketLabels(locale, p.Unit, p.Buckets), 6), Note: longestLine(locale, p)}
	for _, row := range p.Rows() {
		r := card.PhaseRow{Name: row[0].Artist}
		for _, ph := range row {
			r.Blocks = append(r.Blocks, [2]float64{float64(ph.From) / n, float64(ph.To+1) / n})
			r.Shares = append(r.Shares, min(1, ph.Share))
		}
		e.Rows = append(e.Rows, r)
	}
	return e, phasesSummary(locale, p)
}

// origins groups the country chart rows: plays per ISO code, the coverage and the
// countries without a square on the grid.
type origins struct {
	plays    map[string]int64
	order    []string // by plays
	covered  int64
	total    int64
	unmapped []string
}

func readOrigins(rows []db.MetadataChartRow, total int64) origins {
	o := origins{plays: map[string]int64{}, total: total}
	for _, row := range rows {
		if row.Chart != "countries" {
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(row.Value))
		o.plays[code] += row.Count
		o.order = append(o.order, code)
		o.covered = row.Covered
		if !extras.Mapped(code) {
			o.unmapped = append(o.unmapped, code)
		}
	}
	return o
}

func (o origins) coverage() float64 {
	if o.total == 0 {
		return 0
	}
	return float64(o.covered) / float64(o.total)
}

func (o origins) enough() bool {
	return o.total > 0 && o.coverage() >= extras.MinCoverage && len(o.plays) > 0
}

func countryName(locale *i18n.View, code string) string {
	tag := language.English
	if locale != nil {
		tag = language.Make(locale.Tag)
	}
	if region, err := language.ParseRegion(code); err == nil {
		if name := display.Regions(tag).Name(region); name != "" {
			return name
		}
	}
	return code
}

func originsReason(locale *i18n.View, o origins) string {
	return formatted(locale, "extras.origins.coverage", "Only {{.Share}} of the {{.Total}} plays of this period have an artist country; the map needs 30%.",
		map[string]any{"Share": percent(locale, o.coverage()), "Total": locale.Number(o.total)})
}

func originsSummary(locale *i18n.View, o origins) string {
	parts := []string{}
	for i, code := range o.order {
		if i == 10 {
			break
		}
		parts = append(parts, countryName(locale, code)+" "+playCount(locale, o.plays[code]))
	}
	return formatted(locale, "extras.origins.desc", "Artist countries: {{.List}}. {{.Share}} of the plays have a country.",
		map[string]any{"List": strings.Join(parts, ", "), "Share": percent(locale, o.coverage())})
}

func unmappedLine(locale *i18n.View, o origins) string {
	if len(o.unmapped) == 0 {
		return ""
	}
	names := []string{}
	for _, code := range o.unmapped {
		names = append(names, countryName(locale, code))
	}
	return formatted(locale, "extras.origins.unmapped", "Not on the map: {{.List}}.", map[string]any{"List": strings.Join(names, ", ")})
}

func (o origins) peak() int64 {
	var peak int64
	for _, n := range o.plays {
		peak = max(peak, n)
	}
	return peak
}

const tileSize, tileGap = 30, 4

func originsView(locale *i18n.View, o origins) *OriginsView {
	if !o.enough() {
		return &OriginsView{Reason: originsReason(locale, o)}
	}
	v := &OriginsView{Desc: originsSummary(locale, o), Unmapped: unmappedLine(locale, o),
		Size: extras.GridCols*(tileSize+tileGap) - tileGap, Height: extras.GridRows*(tileSize+tileGap) - tileGap}
	peak := o.peak()
	for _, t := range extras.Tiles() {
		tile := OriginTile{X: t.Col * (tileSize + tileGap), Y: t.Row * (tileSize + tileGap), Title: countryName(locale, t.Code)}
		if n := o.plays[t.Code]; n > 0 {
			tile.Opacity = fmt.Sprintf("%.3f", extras.Intensity(n, peak))
			tile.Title += " · " + playCount(locale, n)
		}
		v.Tiles = append(v.Tiles, tile)
	}
	return v
}

func originsExtra(locale *i18n.View, o origins) (*card.Extra, string) {
	e := &card.Extra{Cols: extras.GridCols, RowsN: extras.GridRows, Note: unmappedLine(locale, o)}
	peak := o.peak()
	for _, t := range extras.Tiles() {
		e.Tiles = append(e.Tiles, card.Tile{Col: t.Col, Row: t.Row, Level: extras.Intensity(o.plays[t.Code], peak)})
	}
	for _, code := range o.order {
		// The card legend shows the bare number, so long country names keep their room.
		e.Legend = append(e.Legend, card.Item{Name: countryName(locale, code), Count: locale.Number(o.plays[code])})
	}
	return e, originsSummary(locale, o)
}

// readCountries reads the country chart and the listen total of a timeframe.
func (h *Pages) readCountries(ctx context.Context, tf db.Timeframe, now time.Time) (origins, error) {
	store, ok := h.store.(metadataChartsStore)
	if !ok {
		return origins{}, fmt.Errorf("origins store unavailable")
	}
	tf, _, _ = resolvedRange(tf, now)
	rows, err := store.MetadataCharts(ctx, tf)
	if err != nil {
		return origins{}, err
	}
	total, err := h.store.CountListens(ctx, tf)
	if err != nil {
		return origins{}, err
	}
	return readOrigins(rows, total), nil
}
