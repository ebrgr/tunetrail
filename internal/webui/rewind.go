package webui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

// serveRewind renders period data only after profile visibility checks (ISSUE-375: no fingerprint read).
func (h *Pages) serveRewind(w http.ResponseWriter, r *http.Request, p LivePage) {
	now := h.options.Now()
	selection, err := webquery.Rewind(r, now, h.options.ForcedTimezone)
	if err != nil {
		h.fail(w, r, p, http.StatusBadRequest)
		return
	}
	loc := selection.Timeframe.Timezone
	now = now.In(loc)
	title := fmt.Sprintf("Your %d Rewind", selection.Year)
	if selection.Month > 0 {
		title = fmt.Sprintf("Your %s %d Rewind", p.Locale.Month(time.Month(selection.Month), false), selection.Year)
	}
	if p.Locale != nil {
		localized := p.Locale.Format("rewind.title", map[string]any{"Period": strings.TrimPrefix(strings.TrimSuffix(title, " Rewind"), "Your ")}, nil)
		if localized != "rewind.title" {
			title = localized
		}
	}
	periodLabel := strconv.Itoa(selection.Year)
	if selection.Month > 0 {
		periodLabel = capitalizeFirst(p.Locale.Month(time.Month(selection.Month), false)) + " " + periodLabel
	}
	stats, err := summary.GenerateSummary(r.Context(), h.store, int32(p.Profile.ID), selection.Timeframe, title, now)
	if err != nil {
		logger.FromContext(r.Context()).Err(err).Msg("HTML rewind summary failed")
		h.fail(w, r, p, http.StatusInternalServerError)
		return
	}
	firstUnix, firstErr := h.store.GetFirstListenUnix(r.Context())
	if firstErr != nil && !errors.Is(firstErr, db.ErrNotFound) {
		logger.FromContext(r.Context()).Err(firstErr).Msg("HTML rewind first activity failed")
		h.fail(w, r, p, http.StatusInternalServerError)
		return
	}
	var first *time.Time
	if firstErr == nil {
		t := time.Unix(firstUnix, 0).In(loc)
		if !t.After(now) {
			first = &t
		}
	}
	page := &RewindPage{
		PeriodLabel: periodLabel,
		Title:       title, Year: selection.Year, Month: selection.Month, ShowTime: selection.ShowTime,
		InProgress: selection.InProgress, Stats: stats,
		Empty: stats.Plays == 0,
	}
	artistGroup, albumGroup, trackGroup := RewindGroup{Title: translated(p.Locale, "rewind.top_artist", "Top Artist")}, RewindGroup{Title: translated(p.Locale, "rewind.top_album", "Top Album")}, RewindGroup{Title: translated(p.Locale, "rewind.top_track", "Top Track")}
	for _, entry := range stats.TopArtists {
		artistGroup.Items = append(artistGroup.Items, RewindItem{artistItem(p.Profile.Slug, entry.Item, entry.Rank), entry.Item.TimeListened / 60})
	}
	for _, entry := range stats.TopAlbums {
		albumGroup.Items = append(albumGroup.Items, RewindItem{albumItem(p.Profile.Slug, entry.Item, entry.Rank), entry.Item.TimeListened / 60})
	}
	for _, entry := range stats.TopTracks {
		trackGroup.Items = append(trackGroup.Items, RewindItem{trackItem(p.Profile.Slug, entry.Item, entry.Rank), entry.Item.TimeListened / 60})
	}
	page.Groups = []RewindGroup{artistGroup, albumGroup, trackGroup}
	// Resolve only the three selected leaders; counts and period plays share the discovery query.
	for _, category := range []struct {
		key    string
		unique int
		result db.Discovery
	}{
		{"unit.artists", stats.UniqueArtists, stats.ArtistDiscovery},
		{"unit.albums", stats.UniqueAlbums, stats.AlbumDiscovery},
		{"unit.tracks", stats.UniqueTracks, stats.TrackDiscovery},
	} {
		d := RewindDiscovery{Title: p.Locale.Quantity(category.key, int64(category.unique)), New: int(category.result.Count), Unique: category.unique}
		if d.Unique > 0 {
			d.Percent = float32(100 * float64(d.New) / float64(d.Unique))
		}
		if category.result.ID > 0 {
			var item Item
			switch category.key {
			case "unit.artists":
				a, loadErr := h.store.GetArtist(r.Context(), db.GetArtistOpts{ID: category.result.ID})
				err = loadErr
				if err == nil {
					item = artistItem(p.Profile.Slug, a, 0)
				}
			case "unit.albums":
				a, loadErr := h.store.GetAlbum(r.Context(), db.GetAlbumOpts{ID: category.result.ID})
				err = loadErr
				if err == nil {
					item = albumItem(p.Profile.Slug, a, 0)
				}
			case "unit.tracks":
				a, loadErr := h.store.GetTrack(r.Context(), db.GetTrackOpts{ID: category.result.ID})
				err = loadErr
				if err == nil {
					item = trackItem(p.Profile.Slug, a, 0)
				}
			}
			if err != nil {
				logger.FromContext(r.Context()).Err(err).Msg("HTML rewind discovery failed")
				h.fail(w, r, p, http.StatusInternalServerError)
				return
			}
			item.Count = category.result.Plays
			d.Leader = &item
		}
		page.Discoveries = append(page.Discoveries, d)
	}

	if !page.Empty {
		// The share page keeps the selected period and zone (ISSUE-099).
		share := cloneQuery(selection.Query)
		share.Set("year", strconv.Itoa(selection.Year))
		if selection.Month > 0 {
			share.Set("month", strconv.Itoa(selection.Month))
		}
		page.ShareURL = queryURL("/"+p.Profile.Slug+"/rewind/share", share)
	}
	buildRewindChoices(page, selection.Query, "/"+p.Profile.Slug+"/rewind", now, first)
	for i := range page.Months {
		page.Months[i].Label = capitalizeFirst(p.Locale.Month(time.Month(i+1), true))
	}
	page.Monthly.Label = translated(p.Locale, "rewind.monthly", page.Monthly.Label)
	page.Yearly.Label = translated(p.Locale, "rewind.yearly", page.Yearly.Label)
	p.Rewind, p.Title, p.Timezone, p.Params = page, title, loc.String(), selection.Query
	h.render(w, r, p)
}

// capitalizeFirst upper-cases the first letter of a localized month name, so pt-BR months read
// "Novembro" in both the period heading and the month list (ISSUE-271).
func capitalizeFirst(text string) string {
	r := []rune(text)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

// Each destination is fully represented in a link; December also offers the partial current year.
func buildRewindChoices(p *RewindPage, base url.Values, path string, now time.Time, first *time.Time) {
	startYear := now.Year() - 10
	if first != nil {
		startYear = first.Year()
	}
	if startYear < 1 {
		startYear = 1
	}
	if startYear > now.Year() {
		startYear = now.Year()
	}
	periodURL := func(year, month int) string {
		q := cloneQuery(base)
		q.Set("year", strconv.Itoa(year))
		q.Del("month")
		if month > 0 {
			q.Set("month", strconv.Itoa(month))
		}
		return queryURL(path, q)
	}
	validMonths := func(year int) (int, int) {
		firstMonth, lastMonth := 1, 12
		if first != nil && year == first.Year() {
			firstMonth = int(first.Month())
		}
		if year == now.Year() {
			lastMonth = int(now.Month()) - 1
		}
		return firstMonth, lastMonth
	}
	lastAnnualYear := now.Year() - 1
	if now.Month() == time.December {
		lastAnnualYear = now.Year()
	}
	p.Monthly = RewindChoice{Label: "Monthly", Current: p.Month > 0, Disabled: true}
	p.Yearly = RewindChoice{Label: "Yearly", Current: p.Month == 0, Disabled: true}
	for year := now.Year(); year >= startYear; year-- {
		minMonth, maxMonth := validMonths(year)
		if p.Monthly.Disabled && minMonth <= maxMonth {
			m := maxMonth
			if p.Year == year && p.Month > 0 {
				m = max(minMonth, min(p.Month, maxMonth))
			}
			p.Monthly.URL, p.Monthly.Disabled = periodURL(year, m), false
		}
		if p.Yearly.Disabled && year <= lastAnnualYear {
			p.Yearly.URL, p.Yearly.Disabled = periodURL(year, 0), false
		}
		if p.Month == 0 {
			if year <= lastAnnualYear {
				p.Years = append(p.Years, RewindChoice{Label: strconv.Itoa(year), URL: periodURL(year, 0), Current: p.Year == year, InProgress: year == now.Year()})
			}
		} else if minMonth <= maxMonth {
			m := maxMonth
			if p.Month > 0 {
				m = max(minMonth, min(p.Month, maxMonth))
			}
			p.Years = append(p.Years, RewindChoice{Label: strconv.Itoa(year), URL: periodURL(year, m), Current: p.Year == year})
		}
	}
	if p.Year >= startYear && p.Year <= now.Year() {
		minMonth, maxMonth := validMonths(p.Year)
		if minMonth <= maxMonth {
			m := maxMonth
			if p.Month > 0 {
				m = max(minMonth, min(p.Month, maxMonth))
			}
			p.Monthly.URL, p.Monthly.Disabled = periodURL(p.Year, m), false
		}
		if p.Year <= lastAnnualYear {
			p.Yearly.URL, p.Yearly.Disabled = periodURL(p.Year, 0), false
		}
	}
	// Adjacent year links use the same available years and preserve presentation settings.
	for i, year := range p.Years {
		if year.Current {
			if i+1 < len(p.Years) {
				p.PreviousYear = p.Years[i+1]
			}
			if i > 0 {
				p.NextYear = p.Years[i-1]
			}
			break
		}
	}
	if p.Month > 0 {
		minMonth, maxMonth := validMonths(p.Year)
		for month := 1; month <= 12; month++ {
			enabled := p.Year >= startYear && p.Year <= now.Year() && month >= minMonth && month <= maxMonth
			choice := RewindChoice{Label: time.Month(month).String()[:3], Current: p.Month == month, Disabled: !enabled}
			if enabled {
				choice.URL = periodURL(p.Year, month)
			}
			p.Months = append(p.Months, choice)
		}
	}
}
