package webui

import (
	"context"
	"fmt"
	"image"
	"math"
	"net/url"
	"os"
	"strings"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/card"
	"github.com/ebrgr/tunetrail/internal/coveraccent"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/google/uuid"
)

// Recut and collage cards of the rewind share page (ISSUE-366). The poster, track,
// records and five cards cover the year; the collage covers the selected period.
const (
	// minDurationShare is the share of listens with a known duration below which the
	// poster hides its minutes: the sum would undercount too much.
	minDurationShare = 0.8
	// recutListens bounds the listens read for sessions and duration coverage of a year.
	recutListens = 50000
	// albumCandidates bounds the albums read for the collage and the colour band.
	albumCandidates = 40
	bandSegments    = 10
	minCollageSide  = 3
	maxCollageSide  = 5
)

// shareModel is one card of the share page.
type shareModel = struct {
	kind       card.Kind
	month      int
	key, title string
}

// recutModels are appended after the original models of the share page.
func recutModels(month int) []shareModel {
	return []shareModel{
		{card.KindPoster, 0, "card.poster", "Year poster"},
		{card.KindTrack, 0, "card.the_track", "The track"},
		{card.KindRecords, 0, "card.the_records", "The records"},
		{card.KindFive, 0, "card.the_five", "The five"},
		{card.KindCollage, month, "card.collage", "Album collage"},
	}
}

// shareSets links the two sets of the share page; the recut set is a separate view so
// that one page never asks for more images than the card gate admits.
func shareSets(p LivePage, base string, query url.Values, recut bool) []RewindChoice {
	original, other := cloneQuery(query), cloneQuery(query)
	original.Del("set")
	other.Set("set", "recut")
	return []RewindChoice{
		{Label: translated(p.Locale, "card.set_rewind", "Rewind"), URL: queryURL(base+"/share", original), Current: !recut},
		{Label: translated(p.Locale, "card.set_recut", "Recut"), URL: queryURL(base+"/share", other), Current: recut},
	}
}

// knownKind accepts the original three models and the kinds of recut.go.
func knownKind(kind card.Kind) bool {
	switch kind {
	case card.KindTop5, card.KindMonth, card.KindAnnual, card.KindPoster, card.KindTrack, card.KindRecords, card.KindFive, card.KindCollage:
		return true
	}
	return false
}

// monthlyKind reports the models that only exist for a month.
func monthlyKind(kind card.Kind) bool { return kind == card.KindTop5 || kind == card.KindMonth }

// yearlyKind reports the models that always cover the whole year.
func yearlyKind(kind card.Kind) bool {
	switch kind {
	case card.KindAnnual, card.KindPoster, card.KindTrack, card.KindRecords, card.KindFive:
		return true
	}
	return false
}

// forKind adapts a request to one card: yearly cards drop the month.
func forKind(c cardRequest, kind card.Kind) cardRequest {
	c.kind = kind
	if yearlyKind(kind) && c.selection.Month != 0 {
		c.selection.Month, c.selection.Timeframe.Month = 0, 0
		c.selection.Query = cloneQuery(c.selection.Query)
		c.selection.Query.Del("month")
	}
	if yearlyKind(kind) {
		c.selection.InProgress = c.selection.Year == c.at.In(c.selection.Timeframe.Timezone).Year()
	}
	return c
}

// buildCard reads the period and resolves every string and colour of one card.
// errTooFewPlays means the card is not offered for this period.
func (h *Pages) buildCard(ctx context.Context, p LivePage, c cardRequest) (card.Spec, error) {
	stats, err := h.periodStats(ctx, p.Profile.ID, c, c.selection.Month)
	if err != nil {
		return card.Spec{}, err
	}
	return h.cardDetails(ctx, p, c, stats, false)
}

// cardDetails shares availability and text between the HTML and PNG paths. Only
// the image needs cover colours and the decorative band.
func (h *Pages) cardDetails(ctx context.Context, p LivePage, c cardRequest, stats *summary.Summary, textOnly bool) (card.Spec, error) {
	spec := h.cardSpec(p, c, stats)
	ctx = db.WithProfile(ctx, int32(p.Profile.ID))
	tf := c.selection.Timeframe
	tf.Month = c.selection.Month
	switch c.kind {
	case card.KindMonth:
		if !textOnly && len(spec.Items) > 0 {
			spec.Accent = h.cardAccent(ctx, spec.Items[0].Cover, spec.Palette)
		}
		return spec, nil
	case card.KindTop5, card.KindAnnual:
		return spec, nil
	}
	r := &card.Recut{}
	var albums []db.RankedItem[*models.Album]
	if !textOnly || c.kind == card.KindCollage {
		page, err := h.store.GetTopAlbumsPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: albumCandidates, Timeframe: tf})
		if err != nil {
			return card.Spec{}, err
		}
		albums = page.Items
	}
	if !textOnly {
		r.Band = h.band(ctx, albums, spec.Palette)
	}
	spec.Recut = r
	locale := p.Locale
	year := fmt.Sprint(c.selection.Year)
	spec.Kicker = "TuneTrail · " + year
	var err error
	switch c.kind {
	case card.KindPoster:
		err = h.poster(ctx, locale, tf, c, stats, &spec)
	case card.KindTrack:
		if len(stats.TopTracks) == 0 {
			return card.Spec{}, errTooFewPlays
		}
		t := stats.TopTracks[0].Item
		r.Highlight = translated(locale, "card.the_track", "The track")
		r.Hero = card.Item{Name: t.Title, Sub: artistNames(t.Artists), Cover: imageurl.ID(t.Image)}
		r.Big, r.BigLabel = locale.Number(t.ListenCount), unitName(locale, "unit.plays", int(t.ListenCount))
		r.BigSub = formatted(locale, "card.of_tracks", "of {{.Count}} tracks you played", map[string]any{"Count": locale.Number(stats.UniqueTracks)})
	case card.KindRecords:
		if len(stats.TopAlbums) < 2 {
			return card.Spec{}, errTooFewPlays
		}
		a := stats.TopAlbums[0].Item
		r.Highlight = translated(locale, "card.the_records", "The records")
		r.Section = translated(locale, "card.also_on_repeat", "Also on repeat")
		r.Hero = card.Item{Name: a.Title, Sub: artistNames(a.Artists), Count: playCount(locale, a.ListenCount), Cover: imageurl.ID(a.Image)}
		for _, entry := range stats.TopAlbums[1:min(5, len(stats.TopAlbums))] {
			spec.Items = append(spec.Items, card.Item{Name: entry.Item.Title, Count: playCount(locale, entry.Item.ListenCount), Cover: imageurl.ID(entry.Item.Image)})
		}
	case card.KindFive:
		if len(stats.TopArtists) < 5 {
			return card.Spec{}, errTooFewPlays
		}
		r.Highlight = translated(locale, "card.the_five", "The five")
		r.Big, r.BigLabel = locale.Number(stats.UniqueArtists), translated(locale, "card.artists_in_year", "artists this year")
		r.BigSub = translated(locale, "card.five_sub", "these five stayed with you the longest")
		for _, entry := range stats.TopArtists[:5] {
			a := entry.Item
			spec.Items = append(spec.Items, card.Item{Name: a.Name, Count: locale.Number(a.ListenCount), Cover: imageurl.ID(a.Image)})
			r.Weights = append(r.Weights, a.ListenCount)
		}
	case card.KindCollage:
		err = h.collage(locale, c, albums, &spec)
	}
	if err != nil {
		return card.Spec{}, err
	}
	if textOnly {
		return spec, nil
	}
	hero := r.Hero.Cover
	if c.kind == card.KindFive || c.kind == card.KindCollage {
		hero = spec.Items[0].Cover
	}
	spec.Accent = h.cardAccent(ctx, hero, spec.Palette)
	return spec, nil
}

// poster fills the year poster: minutes, top artist, six totals and five albums.
func (h *Pages) poster(ctx context.Context, locale *i18n.View, tf db.Timeframe, c cardRequest, stats *summary.Summary, spec *card.Spec) error {
	r := spec.Recut
	if len(stats.TopArtists) == 0 || len(stats.TopTracks) == 0 {
		return errTooFewPlays
	}
	from, to := db.TimeframeToTimeRange(tf)
	rows, err := h.store.GetSessionListens(ctx, db.SessionListen{ListenedAt: to.Unix(), TrackID: math.MaxInt32, EventID: "\U0010FFFF"}, false, recutListens)
	if err != nil {
		return err
	}
	// Rows are newest first; keep the ones of the period.
	for i, row := range rows {
		if row.ListenedAt < db.DatedListenFrom(from).Unix() {
			rows = rows[:i]
			break
		}
	}
	known := 0
	for _, row := range rows {
		if row.Duration > 0 {
			known++
		}
	}
	coverage := 0.0
	if len(rows) > 0 {
		coverage = float64(known) / float64(len(rows))
	}
	r.ShowMinutes = coverage >= minDurationShare && stats.MinutesListened > 0
	if coverage < 1 {
		r.MinutesPrefix = "≈"
	}
	r.Big = locale.Number(stats.MinutesListened)
	r.BigLabel = translated(locale, "card.minutes_of_music", "minutes of music")
	r.BigSub = formatted(locale, "card.hours_of_year", "{{.Count}} hours of your year", map[string]any{"Count": locale.Number(stats.MinutesListened / 60)})
	a := stats.TopArtists[0].Item
	r.Hero = card.Item{Label: translated(locale, "card.top_artist", "Top artist"), Name: a.Name, Sub: playCount(locale, a.ListenCount), Cover: imageurl.ID(a.Image)}
	r.Section = translated(locale, "card.the_records", "The records")
	streak, err := h.store.GetLongestListenStreak(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: tf.Timezone, Now: c.at})
	if err != nil {
		return err
	}
	var longest int64
	for _, s := range groupSessions(rows) {
		longest = max(longest, s.End-s.Start)
	}
	session := sessionLength(longest)
	if session == "" {
		session = "—"
	}
	var top5 int64
	for _, entry := range stats.TopArtists {
		top5 += entry.Item.ListenCount
	}
	persona := listeningPersona(top5, int64(stats.Plays))
	spec.Stats = []card.Stat{
		{Value: locale.Number(stats.Plays), Label: unitName(locale, "unit.plays", stats.Plays)},
		{Value: locale.Number(stats.UniqueArtists), Label: unitName(locale, "unit.artists", stats.UniqueArtists)},
		{Value: stats.TopTracks[0].Item.Title, Label: translated(locale, "card.top_track", "Top track")},
		{Value: locale.Quantity("quantity.days", int64(streak)), Label: translated(locale, "card.longest_streak", "Longest streak")},
		{Value: session, Label: translated(locale, "card.longest_session", "Longest session")},
		{Value: translated(locale, "card.persona."+persona, persona), Label: translated(locale, "card.persona", "Listening profile")},
	}
	for _, entry := range stats.TopAlbums {
		spec.Items = append(spec.Items, card.Item{Name: entry.Item.Title, Cover: imageurl.ID(entry.Item.Image)})
	}
	return nil
}

// listeningPersona classifies the weight of the five most played artists (ISSUE-366).
func listeningPersona(top5, plays int64) string {
	if plays <= 0 {
		return "balanced"
	}
	share := float64(top5) / float64(plays)
	switch {
	case share >= 0.6:
		return "devoted"
	case share >= 0.35:
		return "balanced"
	}
	return "explorer"
}

// collage picks the largest square grid the albums with a cached cover can fill,
// without repeating any or using placeholders. Fewer than nine: no card.
func (h *Pages) collage(locale *i18n.View, c cardRequest, albums []db.RankedItem[*models.Album], spec *card.Spec) error {
	var items []card.Item
	for _, entry := range albums {
		a := entry.Item
		if id := imageurl.ID(a.Image); h.hasCover(id) {
			items = append(items, card.Item{Name: a.Title, Sub: artistNames(a.Artists), Cover: id})
		}
	}
	n := collageSide(len(items))
	if n == 0 {
		return errTooFewPlays
	}
	spec.Items = items[:n*n]
	spec.Recut.Grid, spec.Recut.Labels = n, n <= 4
	spec.Title = translated(locale, "card.collage_year", "Albums of the year")
	if c.selection.Month > 0 {
		spec.Title = translated(locale, "card.collage_month", "Albums of the month")
		spec.Kicker = capitalizeFirst(spec.Period)
	}
	return nil
}

// collageSide is the largest n (3 to 5) with n*n <= covers, or 0.
func collageSide(covers int) int {
	for n := maxCollageSide; n >= minCollageSide; n-- {
		if n*n <= covers {
			return n
		}
	}
	return 0
}

// cachedCover reads a card cover from the image cache of the server (#158).
func (h *Pages) cachedCover(ctx context.Context, id uuid.UUID, size int) (image.Image, error) {
	return card.CachedCover(ctx, h.options.ImageCache, id, size)
}

// hasCover reports an image whose source is in the local cache; cards never download.
func (h *Pages) hasCover(id uuid.UUID) bool {
	if id == uuid.Nil {
		return false
	}
	_, err := os.Stat(h.options.ImageCache.BuildImagePath(id, imagecache.ImageSizeSource))
	return err == nil
}

// band takes the cover colour of the most played albums that have one.
func (h *Pages) band(ctx context.Context, albums []db.RankedItem[*models.Album], palette card.Palette) []card.Segment {
	var out []card.Segment
	for _, entry := range albums {
		if len(out) == bandSegments {
			break
		}
		p, ok := h.options.ImageCache.CoverAccent(ctx, imageurl.ID(entry.Item.Image))
		if !ok {
			continue
		}
		if colors, ok := coveraccent.For(p, cardTheme(palette)); ok {
			out = append(out, card.Segment{Color: colors.Fill, Weight: entry.Item.ListenCount})
		}
	}
	return out
}

// cardAccent solves the cover palette for the card theme; nil keeps the theme colours.
func (h *Pages) cardAccent(ctx context.Context, cover uuid.UUID, palette card.Palette) *card.Accent {
	p, ok := h.options.ImageCache.CoverAccent(ctx, cover)
	if !ok {
		return nil
	}
	colors, ok := coveraccent.For(p, cardTheme(palette))
	if !ok {
		return nil
	}
	return &card.Accent{Fill: colors.Fill, Fill2: colors.Fill2, Fill3: colors.Fill3, Label: colors.Label, On: colors.On}
}

// cardTheme: cards have no secondary surface, so the tint is unused there.
func cardTheme(p card.Palette) coveraccent.Theme {
	return coveraccent.Theme{Bg: p.Bg, BgSecondary: p.Bg, Fg: p.Fg, FgSecondary: p.FgSecondary}
}

// cardAlt repeats in text what the image shows, for the share page.
func cardAlt(spec card.Spec) string {
	parts := []string{}
	add := func(s ...string) {
		for _, v := range s {
			if v = strings.TrimSpace(v); v != "" {
				parts = append(parts, v)
			}
		}
	}
	add(spec.Kicker, spec.Title)
	if r := spec.Recut; r != nil {
		add(r.Highlight)
		if spec.Kind != card.KindPoster || r.ShowMinutes {
			add(r.MinutesPrefix+r.Big+" "+r.BigLabel, r.BigSub)
		}
		add(r.Hero.Label, r.Hero.Name, r.Hero.Sub, r.Hero.Count, r.Section)
	}
	for _, s := range spec.Stats {
		add(s.Label + ": " + s.Value)
	}
	for _, item := range spec.Items {
		add(strings.TrimSpace(item.Label + " " + item.Name + " " + item.Sub + " " + item.Count))
	}
	add(spec.Period)
	return strings.Join(parts, ". ")
}
