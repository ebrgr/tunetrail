package webui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/card"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

// Social cards of the rewind (ISSUE-099). Both routes run after the profile read
// authorization of ServeHTTP, so a visitor who cannot read the profile gets 404.

// minCardPlays is the history a period needs before it has a card (ISSUE-098).
const minCardPlays = 5

var errTooFewPlays = errors.New("not enough plays for a card")

type SharePage struct {
	Title, Action string
	Fields        url.Values // the selection kept when the name checkbox is submitted
	ShowName      bool
	Formats       []RewindChoice
	Sets          []RewindChoice // ISSUE-366: the original cards or the recut set
	Cards         []ShareCard
	Extras        []ShareCard // ISSUE-367: genre flow, phases and origins, apart from the rewind cards
}

// ShareCard is one preview; both URLs are empty when the period has too little history.
type ShareCard struct {
	Title, ImageURL, DownloadURL string
	Height                       int
	// Alt repeats the data of the image (ISSUE-366, ISSUE-367); Reason replaces an extra card that the
	// period cannot fill, with the real numbers; PageURL opens the full HTML view.
	Alt, Reason, PageURL string
}

// extraKind reports the ISSUE-367 cards, which work on a month or on a year.
func extraKind(kind card.Kind) bool {
	return kind == card.KindGenres || kind == card.KindPhases || kind == card.KindCountries
}

type cardRequest struct {
	selection webquery.RewindSelection
	at        time.Time
	format    card.Format
	theme     string // empty: the server default
	showName  bool
	kind      card.Kind
	download  bool
	recut     bool // share page only: show the recut set (ISSUE-366)
}

// parseCardRequest validates the share and image parameters and delegates the period
// to the rewind rules. "at" freezes the clock, so that the preview of a period still
// in progress and its download are computed over the same listens.
// forced is the time zone of the server, or nil (#162).
func parseCardRequest(r *http.Request, now time.Time, image bool, forced *time.Location) (cardRequest, error) {
	c := cardRequest{at: now.Truncate(time.Second), format: card.Feed}
	period := url.Values{}
	invalid := func(key string) (cardRequest, error) { return cardRequest{}, fmt.Errorf("invalid %s", key) }
	for key, values := range r.URL.Query() {
		if len(values) != 1 || values[0] == "" {
			return invalid(key)
		}
		value := values[0]
		switch key {
		case "year", "month", "show_time", "tz":
			period.Set(key, value)
		case "format":
			c.format = card.Format(value)
			if c.format != card.Feed && c.format != card.Stories {
				return invalid(key)
			}
		case "theme":
			// A custom or retired browser theme falls back to the server theme.
			if slices.Contains(themeNames, value) {
				c.theme = value
			}
		case "name":
			if value != "1" {
				return invalid(key)
			}
			c.showName = true
		case "at":
			seconds, err := strconv.ParseInt(value, 10, 64)
			if err != nil || !image || seconds <= 0 || seconds > now.Unix() {
				return invalid(key)
			}
			c.at = time.Unix(seconds, 0)
		case "card":
			c.kind = card.Kind(value)
			if !image || (!knownKind(c.kind) && !extraKind(c.kind)) {
				return invalid(key)
			}
		case "set":
			if image || value != "recut" {
				return invalid(key)
			}
			c.recut = true
		case "download":
			if !image || value != "1" {
				return invalid(key)
			}
			c.download = true
		default:
			return invalid(key)
		}
	}
	if image && c.kind == "" {
		return invalid("card")
	}
	clone := r.Clone(r.Context())
	clone.URL.RawQuery = period.Encode()
	selection, err := webquery.Rewind(clone, c.at, forced)
	if err != nil {
		return cardRequest{}, err
	}
	// The monthly models belong to a month; the annual one ignores it.
	if image && monthlyKind(c.kind) && selection.Month == 0 {
		return invalid("month")
	}
	c.at = c.at.In(selection.Timeframe.Timezone)
	c.selection = selection
	// ISSUE-366: yearly kinds (the annual model and the recut cards) drop the month.
	return forKind(c, c.kind), nil
}

// periodStats reads the summary of the selected month, or of the whole year.
func (h *Pages) periodStats(ctx context.Context, profile int, c cardRequest, month int) (*summary.Summary, error) {
	tf := c.selection.Timeframe
	tf.Month = month
	stats, err := summary.GenerateSummary(ctx, h.store, int32(profile), tf, "", c.at)
	if err != nil {
		return nil, err
	}
	if stats.Plays < minCardPlays {
		return nil, errTooFewPlays
	}
	return stats, nil
}

// serveShare lists the previews of a period: both monthly models and the year of the
// month, or only the annual model when a year is selected.
func (h *Pages) serveShare(w http.ResponseWriter, r *http.Request, p LivePage) {
	c, err := parseCardRequest(r, h.options.Now(), false, h.options.ForcedTimezone)
	if err != nil {
		h.fail(w, r, p, http.StatusBadRequest)
		return
	}
	base := "/" + p.Profile.Slug + "/rewind"
	selection := c.selection
	// Presentation choices travel in plain links, so nothing needs JavaScript.
	query := cloneQuery(selection.Query)
	if c.format != card.Feed {
		query.Set("format", string(c.format))
	}
	if c.theme != "" {
		query.Set("theme", c.theme)
	}
	if c.showName {
		query.Set("name", "1")
	}
	if c.recut {
		query.Set("set", "recut")
	}
	page := &SharePage{Title: translated(p.Locale, "card.share", "Share"), Action: base + "/share", Fields: cloneQuery(query), ShowName: c.showName}
	for _, format := range []struct {
		value      card.Format
		key, label string
	}{{card.Feed, "card.feed", "Feed 1080×1350"}, {card.Stories, "card.stories", "Stories 1080×1920"}} {
		q := cloneQuery(query)
		q.Del("format")
		if format.value != card.Feed {
			q.Set("format", string(format.value))
		}
		page.Formats = append(page.Formats, RewindChoice{Label: translated(p.Locale, format.key, format.label), URL: queryURL(base+"/share", q), Current: c.format == format.value})
	}
	page.Fields.Del("name")
	page.Sets = shareSets(p, base, query, c.recut)

	models := []struct {
		kind       card.Kind
		month      int
		key, title string
	}{{card.KindAnnual, 0, "card.annual", "Annual rewind"}}
	if selection.Month > 0 {
		models = append(models[:0],
			struct {
				kind       card.Kind
				month      int
				key, title string
			}{card.KindTop5, selection.Month, "card.top5", "Top 5 of the month"},
			struct {
				kind       card.Kind
				month      int
				key, title string
			}{card.KindMonth, selection.Month, "card.month", "Most played in the month"},
			models[0])
	}
	if c.recut {
		models = recutModels(selection.Month)
	}
	// Share requests reuse ranked rows under the same generation and budget as Home.
	ctx := r.Context()
	if store, ok := h.store.(ReadReuser); ok {
		ctx = store.ReuseReads(ctx)
	}
	// The availability check and every card in the same period share one summary.
	periods := map[int]*summary.Summary{}
	for _, model := range models {
		stats, known := periods[model.month]
		if !known {
			stats, err = h.periodStats(ctx, p.Profile.ID, c, model.month)
			if err != nil && !errors.Is(err, errTooFewPlays) {
				logger.FromContext(r.Context()).Err(err).Msg("HTML share summary failed")
				h.fail(w, r, p, http.StatusInternalServerError)
				return
			}
			periods[model.month] = stats
		}
		item := ShareCard{Title: translated(p.Locale, model.key, model.title), Height: c.format.Height()}
		ok := stats != nil
		if ok {
			spec, err := h.cardDetails(ctx, p, forKind(c, model.kind), stats, true)
			switch {
			case errors.Is(err, errTooFewPlays):
				ok = false
			case err != nil:
				logger.FromContext(r.Context()).Err(err).Msg("HTML share card failed")
				ok = false
			default:
				item.Alt = cardAlt(spec)
			}
		}
		if ok {
			q := cloneQuery(query)
			q.Del("show_time")
			q.Del("set")
			q.Set("card", string(model.kind))
			q.Set("at", strconv.FormatInt(c.at.Unix(), 10))
			if yearlyKind(model.kind) {
				q.Del("month")
			}
			item.ImageURL = queryURL(base+"/card.png", q)
			q.Set("download", "1")
			item.DownloadURL = queryURL(base+"/card.png", q)
		}
		page.Cards = append(page.Cards, item)
	}
	// The extras belong to the original set: the recut set already asks for five images
	// and the card gate admits eight (ISSUE-366, ISSUE-367).
	if !c.recut {
		if err := h.shareExtras(r.Context(), p, c, page, base, query); err != nil {
			// The extras are optional: the rewind cards stay available without them.
			logger.FromContext(r.Context()).Err(err).Msg("HTML share extras failed")
			page.Extras = nil
		}
	}
	p.Share, p.Title, p.Section = page, page.Title, "rewind"
	p.Timezone, p.Params = selection.Timeframe.Timezone.String(), selection.Query
	h.render(w, r, p)
}

// serveCard renders one PNG under the admission, time and size limits of the gate.
func (h *Pages) serveCard(w http.ResponseWriter, r *http.Request, p LivePage) {
	c, err := parseCardRequest(r, h.options.Now(), true, h.options.ForcedTimezone)
	if err != nil {
		http.Error(w, translated(p.Locale, "error.bad_request", "Bad Request"), http.StatusBadRequest)
		return
	}
	data, err := h.cards.Do(r.Context(), func(ctx context.Context, out io.Writer) error {
		if extraKind(c.kind) {
			// The Extras list hides the metadata cards when metadata is off; a direct
			// link must answer the same way.
			if c.kind != card.KindPhases {
				enabled, err := h.metadataEnabled(ctx)
				if err != nil {
					return err
				}
				if !enabled {
					return errTooFewPlays
				}
			}
			// ISSUE-367: the data is checked again here, so a direct link to a period
			// without enough data answers 404 and never draws an empty card.
			extra, _, reason, err := h.extraCard(ctx, p.Locale, c, c.kind)
			if err != nil {
				return err
			}
			if reason != "" {
				return errTooFewPlays
			}
			spec := h.cardSpec(p, c, nil)
			spec.Extra = extra
			return card.Render(ctx, out, spec, h.fonts, h.cachedCover)
		}
		spec, err := h.buildCard(ctx, p, c)
		if err != nil {
			return err
		}
		return card.Render(ctx, out, spec, h.fonts, h.cachedCover)
	})
	switch {
	case err == nil:
	case errors.Is(err, errTooFewPlays):
		http.Error(w, translated(p.Locale, "card.not_enough", "Not enough plays in this period to create a card."), http.StatusNotFound)
		return
	default:
		logger.FromContext(r.Context()).Err(err).Msg("social card failed")
		// Busy, timeout and any other failure are retryable by reloading.
		w.Header().Set("Retry-After", "5")
		http.Error(w, translated(p.Locale, "card.busy", "The image could not be generated now. Try again."), http.StatusServiceUnavailable)
		return
	}
	disposition := "inline"
	if c.download {
		disposition = "attachment"
	}
	name := fmt.Sprintf("tunetrail-%s-%d", c.kind, c.selection.Year)
	if c.selection.Month > 0 {
		name += fmt.Sprintf("-%02d", c.selection.Month)
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s-%s.png"`, disposition, name, c.format))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	_, _ = w.Write(data)
}

// cardSpec resolves every localized string of one card.
func (h *Pages) cardSpec(p LivePage, c cardRequest, stats *summary.Summary) card.Spec {
	locale := p.Locale
	theme := c.theme
	if theme == "" {
		theme = h.options.DefaultTheme
	}
	spec := card.Spec{Kind: c.kind, Format: c.format, Palette: card.PaletteFrom(palettes[theme])}
	if c.showName {
		spec.Profile = p.Profile.Name
	}
	year := strconv.Itoa(c.selection.Year)
	period := year
	if c.selection.Month > 0 {
		period = locale.Month(time.Month(c.selection.Month), false) + " " + year
	}
	spec.Period = period
	if c.selection.InProgress {
		spec.Period = formatted(locale, "card.until", "Through {{.Month}} {{.Day}}, {{.Year}}",
			map[string]any{"Day": c.at.Day(), "Month": locale.Month(c.at.Month(), false), "Year": c.at.Year()})
	}
	switch c.kind {
	case card.KindTop5:
		spec.Kicker = formatted(locale, "rewind.title", "Your {{.Period}} Rewind", map[string]any{"Period": period})
		spec.Title = fmt.Sprintf("Top %d", len(stats.TopTracks))
		for _, entry := range stats.TopTracks {
			track := entry.Item
			spec.Items = append(spec.Items, card.Item{Name: track.Title, Sub: artistNames(track.Artists),
				Count: playCount(locale, track.ListenCount), Cover: imageurl.ID(track.Image)})
		}
	case card.KindMonth:
		spec.Kicker = capitalizeFirst(period)
		spec.Title = translated(locale, "card.most_played", "Most played")
		spec.Items = leaders(locale, stats)
	case card.KindAnnual:
		spec.Kicker = translated(locale, "card.your_rewind", "Your Rewind")
		spec.Title, spec.InProgress = year, c.selection.InProgress
		spec.Items = leaders(locale, stats)
		average := locale.Decimal(float64(stats.AvgPlaysPerDay))
		for _, stat := range []struct {
			key   string
			value int
		}{{"unit.minutes", stats.MinutesListened}, {"unit.plays", stats.Plays}, {"unit.artists", stats.UniqueArtists},
			{"unit.albums", stats.UniqueAlbums}, {"unit.tracks", stats.UniqueTracks}} {
			spec.Stats = append(spec.Stats, card.Stat{Value: locale.Number(stat.value), Label: unitName(locale, stat.key, stat.value)})
		}
		spec.Stats = append(spec.Stats, card.Stat{Value: average, Label: translated(locale, "ui.plays_day", "Plays / day")})
	case card.KindGenres, card.KindPhases, card.KindCountries:
		spec.Kicker = formatted(locale, "rewind.title", "Your {{.Period}} Rewind", map[string]any{"Period": period})
		spec.Title, _ = extraTitle(locale, c.kind)
	}
	return spec
}

// leaders returns the artist, album and track at the top of the period, when present.
func leaders(locale *i18n.View, stats *summary.Summary) []card.Item {
	items := []card.Item{}
	add := func(label, name string, plays, seconds int64, image models.ImageList) {
		sub := playCount(locale, plays) + " · " + formatted(locale, "card.minutes", "{{.Count}} min", map[string]any{"Count": locale.Number(seconds / 60)})
		items = append(items, card.Item{Label: label, Name: name, Sub: sub, Cover: imageurl.ID(image)})
	}
	if len(stats.TopArtists) > 0 {
		a := stats.TopArtists[0].Item
		add(translated(locale, "card.artist", "Artist"), a.Name, a.ListenCount, a.TimeListened, a.Image)
	}
	if len(stats.TopAlbums) > 0 {
		a := stats.TopAlbums[0].Item
		add(translated(locale, "card.album", "Album"), a.Title, a.ListenCount, a.TimeListened, a.Image)
	}
	if len(stats.TopTracks) > 0 {
		t := stats.TopTracks[0].Item
		add(translated(locale, "card.track", "Track"), t.Title, t.ListenCount, t.TimeListened, t.Image)
	}
	return items
}

func artistNames(artists []models.SimpleArtist) string {
	names := make([]string, 0, len(artists))
	for _, artist := range artists {
		names = append(names, artist.Name)
	}
	return strings.Join(names, ", ")
}

// formatted fills a catalog message, or the English fallback when there is no catalog.
func formatted(locale *i18n.View, key, fallback string, data map[string]any) string {
	if locale != nil {
		if text := locale.Format(key, data, nil); text != key {
			return text
		}
	}
	for name, value := range data {
		fallback = strings.ReplaceAll(fallback, "{{."+name+"}}", fmt.Sprint(value))
	}
	return fallback
}

func playCount(locale *i18n.View, count int64) string {
	if locale != nil {
		if text := locale.Quantity("quantity.plays", count); text != "quantity.plays" {
			return text
		}
	}
	return fmt.Sprintf("%d plays", count)
}

// unitName follows the plural rule of the rewind statistics, without the number.
func unitName(locale *i18n.View, key string, count int) string {
	plural := count
	if count == 0 {
		plural = 2
	}
	if locale != nil {
		if text := locale.Format(key, nil, plural); text != key {
			return text
		}
	}
	return strings.TrimPrefix(key, "unit.")
}

// extraTitle returns the localized title of an extra card and the path of its page.
func extraTitle(locale *i18n.View, kind card.Kind) (string, string) {
	switch kind {
	case card.KindGenres:
		return translated(locale, "extras.flow.title", "Genre flow"), "chart/top/genres"
	case card.KindPhases:
		return translated(locale, "extras.phases.title", "Phases of obsession"), "obsessions"
	default:
		return translated(locale, "extras.origins.title", "Origins"), "chart/top/countries"
	}
}

// extraCard reads one extra card over the selected month or year. A non-empty reason
// means the period cannot fill it; alt then stays empty.
func (h *Pages) extraCard(ctx context.Context, locale *i18n.View, c cardRequest, kind card.Kind) (*card.Extra, string, string, error) {
	tf := c.selection.Timeframe
	switch kind {
	case card.KindGenres:
		f, err := h.readGenreFlow(ctx, tf, c.at)
		if err != nil || !f.Enough() {
			return nil, "", flowReason(locale, f), err
		}
		extra, alt := genreFlowExtra(locale, f)
		return extra, alt, "", nil
	case card.KindPhases:
		ph, err := h.readPhases(ctx, tf, c.at)
		if err != nil || !ph.Enough() {
			return nil, "", phasesReason(locale, ph), err
		}
		extra, alt := phasesExtra(locale, ph)
		return extra, alt, "", nil
	default:
		o, err := h.readCountries(ctx, tf, c.at)
		if err != nil || !o.enough() {
			return nil, "", originsReason(locale, o), err
		}
		extra, alt := originsExtra(locale, o)
		return extra, alt, "", nil
	}
}

// shareExtras lists the extra cards under their own "Extras" heading. The genre flow
// needs three months, so a single month never offers it (ISSUE-367).
func (h *Pages) shareExtras(ctx context.Context, p LivePage, c cardRequest, page *SharePage, base string, query url.Values) error {
	if _, ok := h.store.(ExtrasStore); !ok {
		return nil
	}
	enabled, err := h.metadataEnabled(ctx)
	if err != nil {
		return err
	}
	kinds := []card.Kind{card.KindPhases}
	if enabled {
		kinds = []card.Kind{card.KindGenres, card.KindPhases, card.KindCountries}
		if c.selection.Month > 0 {
			kinds = []card.Kind{card.KindPhases, card.KindCountries}
		}
	}
	pageQuery := url.Values{"period": {"year"}, "year": {strconv.Itoa(c.selection.Year)}}
	if c.selection.Month > 0 {
		pageQuery.Set("period", "month")
		pageQuery.Set("month", strconv.Itoa(c.selection.Month))
	}
	for _, kind := range kinds {
		_, alt, reason, err := h.extraCard(ctx, p.Locale, c, kind)
		if err != nil {
			return err
		}
		title, pagePath := extraTitle(p.Locale, kind)
		item := ShareCard{Title: title, Height: c.format.Height(), Alt: alt, Reason: reason,
			PageURL: queryURL("/"+p.Profile.Slug+"/"+pagePath, pageQuery)}
		if reason == "" {
			q := cloneQuery(query)
			q.Del("show_time")
			q.Set("card", string(kind))
			q.Set("at", strconv.FormatInt(c.at.Unix(), 10))
			item.ImageURL = queryURL(base+"/card.png", q)
			q.Set("download", "1")
			item.DownloadURL = queryURL(base+"/card.png", q)
		}
		page.Extras = append(page.Extras, item)
	}
	return nil
}
