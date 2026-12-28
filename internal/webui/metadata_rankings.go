package webui

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

type MetadataRankingRow struct {
	db.MetadataChartRow
	Flag string
}

type MetadataRanking struct {
	Rows           []MetadataRankingRow
	Covered, Total int64
	Kind           string
	Graph          *MetadataGraph
	// ISSUE-367: the genre flow and the origins map follow the list on the first page.
	Flow    *GenreFlowView
	Origins *OriginsView
}

// metadataKind keeps descriptive rankings distinct from catalog entity rankings.
func metadataKind(kind string) bool {
	return kind == "genres" || kind == "decades" || kind == "countries"
}

// loadMetadataRanking shares count-scaled graphs with home while retaining scoped pagination and labels.
func (h *Pages) loadMetadataRanking(ctx context.Context, p *LivePage, kind string) error {
	enabled, enabledErr := h.metadataEnabled(ctx)
	if enabledErr != nil {
		return enabledErr
	}
	if !enabled {
		p.MetadataDisabled = true
		return nil
	}
	store, ok := h.store.(interface {
		MetadataCharts(context.Context, db.Timeframe) ([]db.MetadataChartRow, error)
	})
	if !ok {
		return fmt.Errorf("metadata ranking store unavailable")
	}
	// Resolve one interval for both category counts and the coverage denominator.
	from, to := db.TimeframeToTimeRangeAt(p.Options.Timeframe, h.options.Now())
	p.Options.Timeframe.From, p.Options.Timeframe.To, p.Options.Timeframe.Resolved = from, to, true
	rows, err := store.MetadataCharts(ctx, p.Options.Timeframe)
	if err != nil {
		return err
	}
	total, err := h.store.CountListens(ctx, p.Options.Timeframe)
	if err != nil {
		return err
	}
	graph := buildMetadataGraph(p, kind, rows, total, true)
	ranking := &MetadataRanking{Kind: kind, Total: total, Graph: &graph}
	// ISSUE-367: the map reads the ISO codes and every country, before the rows below
	// are localized and paginated; the flow reads the same period from its own query.
	if p.Options.Page <= 1 {
		switch kind {
		case "countries":
			ranking.Origins = originsView(p.Locale, readOrigins(rows, total))
		case "genres":
			if _, ok := h.store.(extrasStore); ok {
				flow, err := h.readGenreFlow(ctx, p.Options.Timeframe, h.options.Now())
				// The flow is optional: a failed read omits it and keeps the ranking.
				if err != nil {
					logger.FromContext(ctx).Err(err).Msg("HTML genre flow failed")
				} else {
					ranking.Flow = genreFlowView(p.Locale, flow)
				}
			}
		}
	}
	if kind == "decades" {
		var decades []db.MetadataChartRow
		for _, row := range rows {
			if row.Chart == kind {
				decades = append(decades, row)
			}
		}
		rows = allDecadeRows(decades)
	}
	tag := language.English
	if p.Locale != nil {
		tag = language.Make(p.Locale.Tag)
	}
	for _, row := range rows {
		if row.Chart != kind {
			continue
		}
		ranking.Covered = row.Covered
		flag := ""
		if kind == "countries" {
			flag = countryFlagURL(row.Value)
		}
		if kind == "decades" && row.Value == "Pre-1960" {
			row.Value = translated(p.Locale, "metadata.pre1960", "Before 1960")
		}
		if kind == "countries" {
			if region, e := language.ParseRegion(row.Value); e == nil {
				row.Value = display.Regions(tag).Name(region)
			}
		}
		ranking.Rows = append(ranking.Rows, MetadataRankingRow{MetadataChartRow: row, Flag: flag})
	}
	// Pagination uses the same page and limit contract as catalog rankings.
	count := len(ranking.Rows)
	start := int(p.Options.Page-1) * int(p.Options.Limit)
	if start < 0 {
		start = 0
	}
	end := min(start+int(p.Options.Limit), count)
	p.Pager = pageInfo(int32(p.Options.Page), int64(count), end < count)
	if start >= count {
		ranking.Rows = nil
		if ranking.Graph != nil {
			ranking.Graph.Bars = nil
		}
	} else {
		ranking.Rows = ranking.Rows[start:end]
		if ranking.Graph != nil {
			ranking.Graph.Bars = ranking.Graph.Bars[start:end]
		}
	}
	p.MetadataRanking = ranking
	return nil
}

// metadataEnabled defaults to enabled for isolated previews; production supplies the active settings reader.
func (h *Pages) metadataEnabled(ctx context.Context) (bool, error) {
	if h.options.EnrichmentEnabled == nil {
		return true, nil
	}
	return h.options.EnrichmentEnabled(ctx)
}
