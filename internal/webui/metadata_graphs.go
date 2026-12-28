package webui

import (
	"context"
	"fmt"
	"net/url"
	"slices"

	"github.com/ebrgr/tunetrail/internal/db"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

type MetadataBar struct {
	Label, Width, Flag string
	Level              int
	Count              int64
	Album              *Item
}
type MetadataGraph struct {
	Kind, URL      string
	Covered, Total int64
	AllDecades     bool
	Ranking        bool
	Bars           []MetadataBar
}

// loadMetadataGraphs reads all three categories once and reuses the selected-period KPI denominator.
func (h *Pages) loadMetadataGraphs(ctx context.Context, p *LivePage, total int64) error {
	store, ok := h.store.(interface {
		MetadataCharts(context.Context, db.Timeframe) ([]db.MetadataChartRow, error)
	})
	if !ok {
		return fmt.Errorf("metadata graphs store unavailable")
	}
	rows, err := store.MetadataCharts(ctx, p.Options.Timeframe)
	if err != nil {
		return err
	}
	for _, kind := range []string{"genres", "decades", "countries"} {
		p.MetadataGraphs = append(p.MetadataGraphs, buildMetadataGraph(p, kind, rows, total, false))
	}
	return nil
}

// allDecadeRows preserves the standard empty bins in rankings, followed by any future decades.
func allDecadeRows(rows []db.MetadataChartRow) []db.MetadataChartRow {
	byValue := map[string]db.MetadataChartRow{}
	var covered int64
	for _, row := range rows {
		byValue[row.Value] = row
		covered = row.Covered
	}
	var result []db.MetadataChartRow
	for _, label := range []string{"Pre-1960", "1960s", "1970s", "1980s", "1990s", "2000s", "2010s", "2020s"} {
		row, ok := byValue[label]
		if !ok {
			row = db.MetadataChartRow{Chart: "decades", Value: label, Covered: covered}
		}
		result = append(result, row)
		delete(byValue, label)
	}
	for _, row := range rows {
		if _, ok := byValue[row.Value]; ok {
			result = append(result, row)
			delete(byValue, row.Value)
		}
	}
	return result
}

// buildMetadataGraph assigns dense positions by distinct count before limits and preserves chronological decade order.
func buildMetadataGraph(p *LivePage, kind string, rows []db.MetadataChartRow, total int64, allRows bool) MetadataGraph {
	graph := MetadataGraph{Kind: kind, Total: total, Ranking: allRows, AllDecades: kind == "decades" && allRows, URL: queryURL("/"+p.Profile.Slug+"/chart/top/"+kind, url.Values{"period": {p.Period}, "tz": {p.Timezone}})}
	var selected []db.MetadataChartRow
	var peak int64
	counts := map[int64]bool{}
	for _, row := range rows {
		if row.Chart == kind {
			selected = append(selected, row)
			graph.Covered = row.Covered
			peak = max(peak, row.Count)
			if row.Count > 0 {
				counts[row.Count] = true
			}
		}
	}
	// Dense positions are independent of row order: equal counts share the same legend step.
	distinct := make([]int64, 0, len(counts))
	for count := range counts {
		distinct = append(distinct, count)
	}
	slices.Sort(distinct)
	levels := map[int64]int{}
	for i, count := range distinct {
		levels[count] = min(len(distinct)-i, 4)
	}
	if kind == "decades" {
		ordered := allDecadeRows(selected)
		selected = nil
		for _, row := range ordered {
			if allRows || row.Count > 0 {
				selected = append(selected, row)
			}
		}
	} else if !allRows && len(selected) > 10 {
		selected = selected[:10]
	}
	tag := language.English
	if p.Locale != nil {
		tag = language.Make(p.Locale.Tag)
	}
	for _, row := range selected {
		label := row.Value
		if kind == "countries" {
			if region, err := language.ParseRegion(label); err == nil {
				label = display.Regions(tag).Name(region)
			}
		}
		if label == "Pre-1960" {
			label = translated(p.Locale, "metadata.pre1960", "Before 1960")
		}
		width := 0.0
		if peak > 0 {
			width = 100 * float64(row.Count) / float64(peak)
		}
		level := levels[row.Count]
		if level == 0 {
			level = 4
		}
		bar := MetadataBar{Label: label, Count: row.Count, Width: fmt.Sprintf("%.3f", width), Level: level}
		if kind == "countries" {
			bar.Flag = countryFlagURL(row.Value)
		}
		if row.Album != nil {
			album := albumItem(p.Profile.Slug, row.Album, 0)
			bar.Album = &album
		}
		graph.Bars = append(graph.Bars, bar)
	}
	return graph
}
