package webui

import (
	"context"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/logger"
)

// RankChange is one row's movement since the previous period (ISSUE-093). Text is
// the visible label; Label is the full sentence read by screen readers.
type RankChange struct {
	Direction, Arrow, Text, Label string
}

// RankComparison describes the previous interval shown above a compared ranking.
type RankComparison struct {
	From, To time.Time
	ToDate   bool
	// Layout matches the English range header; pt-BR keeps its numeric date.
	Layout string
}

// compareRanking annotates items in place and returns the compared interval. It
// returns nil, leaving the ranking unchanged, when the previous period has
// nothing to rank or its lookup fails.
func (h *Pages) compareRanking(ctx context.Context, kind string, o db.GetItemsOpts, cmp db.Comparison, items []Item, locale *i18n.View) *RankComparison {
	comparison, err := h.readRankComparison(ctx, kind, o, cmp, items, locale)
	logRankComparison(ctx, kind, err)
	return comparison
}

// logRankComparison reports a failed lookup, which never marks the ranking itself as failed.
func logRankComparison(ctx context.Context, kind string, err error) {
	if err != nil {
		logger.FromContext(ctx).Err(err).Msgf("HTML %s comparison failed", kind)
	}
}

// readRankComparison is compareRanking without the log, which Home writes in page order (#108).
func (h *Pages) readRankComparison(ctx context.Context, kind string, o db.GetItemsOpts, cmp db.Comparison, items []Item, locale *i18n.View) (*RankComparison, error) {
	store, ok := h.store.(RankPositionStore)
	if !ok || len(items) == 0 {
		return nil, nil
	}
	ids := make([]int32, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	o.Timeframe = cmp.Previous
	previous, err := store.RankPositions(ctx, kind, o, ids)
	if err != nil {
		return nil, err
	}
	if !previous.Listened {
		return nil, nil
	}
	for i := range items {
		before, played := previous.Ranks[items[i].ID]
		items[i].Change = rankChange(locale, items[i].Rank, before, played)
	}
	layout := "02 Jan 2006 15:04"
	if locale != nil && locale.Tag == "pt-BR" {
		layout = "02/01/2006 15:04"
	}
	return &RankComparison{From: cmp.Previous.From, To: cmp.Previous.To, ToDate: cmp.ToDate, Layout: layout}, nil
}

// rankChange words the difference between two shared ranks; lower is better.
func rankChange(locale *i18n.View, rank, before int64, played bool) *RankChange {
	// places words a plural movement, falling back to English without a catalog.
	places := func(key, word string, n int64) string {
		if locale != nil {
			if value := locale.Quantity(key, n); value != key {
				return value
			}
		}
		unit := "places"
		if n == 1 {
			unit = "place"
		}
		return fmt.Sprintf("%s %d %s since the previous period", word, n, unit)
	}
	short := func(key, fallback string, n int64) string {
		if locale != nil {
			if value := locale.Format(key, map[string]any{"N": n}, nil); value != key {
				return value
			}
		}
		return fmt.Sprintf(fallback, n)
	}
	switch {
	case !played:
		return &RankChange{Direction: "new", Text: translated(locale, "ranking.new", "New"), Label: translated(locale, "ranking.new_label", "New: not played in the previous period")}
	case before > rank:
		return &RankChange{Direction: "up", Arrow: "↑", Text: short("ranking.up", "Up %d", before-rank), Label: places("quantity.rank_up", "Up", before-rank)}
	case before < rank:
		return &RankChange{Direction: "down", Arrow: "↓", Text: short("ranking.down", "Down %d", rank-before), Label: places("quantity.rank_down", "Down", rank-before)}
	default:
		return &RankChange{Direction: "same", Text: translated(locale, "home.change.same", "Same"), Label: translated(locale, "ranking.same_label", "Same position as in the previous period")}
	}
}
