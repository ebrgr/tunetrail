package webui

import (
	"context"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// RediscoveryView is the "worth rediscovering" section of the Home page (ISSUE-301). Its
// universe is the whole dated history, independent of the selected period.
type RediscoveryView struct {
	Pending bool
	Cutoff  time.Time
	Items   []RediscoveredItem
	// Artists are the vanished artists, shown under the tracks (ISSUE-368).
	Artists []VanishedArtist
}

// VanishedArtist is one card of the "artists that vanished" list.
type VanishedArtist struct {
	Item                  Item
	Plays, Peak, Last     string
	ChartTitle, ChartDesc string
	Bars                  []SparkBar
}

// SparkBar is one bar of the monthly chart, in viewBox units.
type SparkBar struct {
	X, Y, Width, Height string
	Peak                bool
}

type RediscoveredItem struct {
	Item       Item
	LastListen time.Time
}

// loadRediscovery leaves the section out when there is no candidate. The context already
// carries the authorized profile, so every read and link stays inside it.
func (h *Pages) loadRediscovery(ctx context.Context, p *LivePage, now time.Time) error {
	cutoff := db.RediscoveryCutoff(now)
	list, err := h.store.GetRediscovery(ctx, cutoff, now)
	if err != nil || (!list.Pending && len(list.Items) == 0 && len(list.Artists) == 0) {
		return err
	}
	view := &RediscoveryView{Pending: list.Pending, Cutoff: cutoff}
	for _, v := range list.Items {
		item := trackItem(p.Profile.Slug, &v.Track, 0)
		item.Count = v.Plays
		view.Items = append(view.Items, RediscoveredItem{Item: item, LastListen: v.LastListen.In(now.Location())})
	}
	loc := now.Location()
	if tz := p.Options.Timeframe.Timezone; tz != nil {
		loc = tz
	}
	for _, a := range list.Artists {
		view.Artists = append(view.Artists, vanishedArtist(artistItem(p.Profile.Slug, &a.Artist, 0), a, now.In(loc), p.Locale))
	}
	p.Rediscovery = view
	return nil
}

// peakWindow is the span of the busiest stretch of an artist (ISSUE-368).
const peakWindow = 30 * 24 * 60 * 60

// busiestStretch finds the most plays inside any 30 consecutive days and when that stretch starts.
// listens is sorted oldest first.
func busiestStretch(listens []int64) (count int, start int64) {
	i := 0
	for j, at := range listens {
		for at-listens[i] >= peakWindow {
			i++
		}
		if n := j - i + 1; n > count {
			count, start = n, listens[i]
		}
	}
	return count, start
}

// monthIndex numbers civil months so that consecutive months differ by one.
func monthIndex(t time.Time) int { return t.Year()*12 + int(t.Month()) - 1 }

// monthlySeries counts plays per month, or per quarter or year when the span is long, from a
// start that always includes the busiest stretch up to the month of now. It returns the counts,
// the bin size in months and the first month index.
func monthlySeries(listens []int64, peakStart int64, now time.Time) (bins []int, size, first int) {
	loc := now.Location()
	end := monthIndex(now)
	first = monthIndex(time.Unix(listens[0], 0).In(loc))
	if peak := monthIndex(time.Unix(peakStart, 0).In(loc)); end-first+1 > 24 {
		// A long history starts a little before the busiest stretch, so the rise stays visible.
		first = max(first, min(peak-5, end-23))
	}
	months := end - first + 1
	size = 1
	if months > 108 {
		size = 12
	} else if months > 36 {
		size = 3
	}
	bins = make([]int, (months+size-1)/size)
	for _, at := range listens {
		if m := monthIndex(time.Unix(at, 0).In(loc)); m >= first && m <= end {
			bins[(m-first)/size]++
		}
	}
	return bins, size, first
}

// vanishedArtist writes one card: totals, the busiest 30 days, the silence and the chart.
func vanishedArtist(item Item, a db.RediscoveryArtist, now time.Time, locale *i18n.View) VanishedArtist {
	loc := now.Location()
	view := VanishedArtist{Item: item, Plays: locale.Quantity("quantity.plays", a.Plays)}
	if len(a.Listens) == 0 {
		return view
	}
	peak, peakStart := busiestStretch(a.Listens)
	view.Peak = locale.Format("rediscovery.artist_peak", map[string]any{"Count": locale.Number(peak), "Date": locale.Date(time.Unix(peakStart, 0).In(loc))}, peak)
	last := a.LastListen.In(loc)
	silence := int64(monthIndex(now) - monthIndex(last))
	if now.Day() < last.Day() {
		silence--
	}
	view.Last = locale.Format("rediscovery.artist_last", map[string]any{"Date": locale.Date(last), "Silence": locale.Quantity("quantity.silence_months", max(silence, 0))}, nil)

	bins, size, first := monthlySeries(a.Listens, peakStart, now)
	label := func(index int) string {
		return locale.Month(time.Month(index%12+1), true) + " " + strconv.Itoa(index/12)
	}
	top, topBin := 0, 0
	for i, n := range bins {
		if n > top {
			top, topBin = n, i
		}
	}
	width := 100.0 / float64(len(bins))
	for i, n := range bins {
		height := 0.0
		if top > 0 {
			height = float64(n) / float64(top) * 30
		}
		if n > 0 {
			height = max(height, 1)
		}
		view.Bars = append(view.Bars, SparkBar{
			X: format1(float64(i)*width + width*0.1), Width: format1(width * 0.8),
			Y: format1(32 - height), Height: format1(height), Peak: i == topBin && top > 0,
		})
	}
	view.ChartTitle = locale.Format("rediscovery.chart_title", map[string]any{"Name": item.Title}, nil)
	view.ChartDesc = locale.Format("rediscovery.chart_desc", map[string]any{
		"From": label(first), "To": label(monthIndex(now)), "Busiest": label(first + topBin*size), "Count": locale.Number(top),
	}, top)
	return view
}

// format1 writes a chart coordinate with one decimal.
func format1(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
