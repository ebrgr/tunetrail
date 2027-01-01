package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/card"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/extras"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/version"
	"github.com/ebrgr/tunetrail/internal/webassets"
	"github.com/ebrgr/tunetrail/internal/webquery"
)

// ReadStore is deliberately independent of the SQLite implementation.
type ReadStore interface {
	listening.StatsStore
	db.ProfileStore
}
type Options struct {
	// EnrichmentEnabled reads the active server switch, not a pending saved value.
	EnrichmentEnabled func(context.Context) (bool, error)
	// Sessions resolves account cookies independently of role.
	Sessions  admin.SessionReader
	Languages *i18n.Catalog
	// ForcedTimezone replaces the time zone of every browser; nil keeps the browser zone (#162).
	ForcedTimezone *time.Location
	// AutomaticNews opens the news after an update, in every page (#163).
	AutomaticNews bool
	DefaultTheme  string
	Now           func() time.Time
	// StreamsDone ends live streams when the server shuts down (ISSUE-084).
	StreamsDone <-chan struct{}
	// RequestImage asks for a background lookup of a missing artist or album image (ISSUE-307).
	RequestImage func(kind string, id int32)
	// ImageCache is where the pages and the cards read covers and their colours (#158).
	ImageCache *imagecache.Cache
	// Heartbeat and StreamLifetime default to 25s and 5 minutes.
	Heartbeat, StreamLifetime time.Duration
}
type Pages struct {
	store     ReadStore
	options   Options
	templates *template.Template
	// Social cards (ISSUE-099): fonts load on first use and the gate bounds rendering.
	fonts *card.Fonts
	cards *card.Gate
	// homesLoading counts the Home requests that are reading their sections (#108).
	homesLoading atomic.Int32
}

// NewHandler binds templates and asset URLs to one validated external generation.
func NewHandler(store ReadStore, options Options) (*Pages, error) {
	tmpl, err := loadTemplates("/web-assets")
	if err != nil {
		return nil, err
	}
	if _, ok := palettes[options.DefaultTheme]; !ok {
		options.DefaultTheme = "yuu"
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	assets, err := webassets.Locate()
	if err != nil {
		return nil, err
	}
	return &Pages{
		store: store, options: options, templates: tmpl,
		fonts: card.NewFonts(filepath.Join(assets, "fonts")),
		cards: card.NewGate(card.MaxActive, card.MaxWaiting, card.Timeout, card.MaxOutput),
	}, nil
}

// ServeHTTP defaults errors to no-store; successful documents select their private cache policy.
func (h *Pages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "Method not allowed", 405)
		return
	}
	w = h.options.Languages.Wrap(w, r)
	p := h.basePage(w, r)
	p.Params = cloneQuery(r.URL.Query())
	p.CurrentURL = r.URL.RequestURI()
	var visited *models.ListeningProfile
	// Do not speculate on any account-specific document, including ordinary users: only a request
	// without a session cookie (ErrNoCookie) may be prefetched.
	_, sessionErr := r.Cookie(adminweb.SessionCookie)
	p.Prefetch = errors.Is(sessionErr, http.ErrNoCookie)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.URL.Path != "/" {
		profile, err := h.store.GetListeningProfile(r.Context(), parts[0])
		if err != nil {
			status := 500
			if errors.Is(err, db.ErrNotFound) {
				status = 404
			}
			h.fail(w, r, p, status)
			return
		}
		// Authorize before dispatching any document or fragment read.
		if admin.AuthorizeAction(p.identity.User, admin.ReadListening, profile) != nil {
			h.fail(w, r, p, http.StatusNotFound)
			return
		}
		// The live stream and its fragment follow the document's read policy (ISSUE-084).
		if len(parts) == 2 && parts[1] == "events" {
			h.serveEvents(w, r, profile.ID)
			return
		}
		if r.URL.Query().Get("partial") == "playing" && adminweb.FragmentRequested(r) {
			h.servePlayingFragment(w, r.WithContext(db.WithProfile(r.Context(), profile.ID)), p, profile, parts)
			return
		}
		visited = profile
		p.Prefetch = p.Prefetch && !profile.RequireLogin
		public := publicProfile(*profile)
		p.Profile = &public
		p.homeHidden = profile.HomeHidden
		r = r.WithContext(db.WithProfile(r.Context(), profile.ID))
		p.Section = "home"
		if len(parts) > 1 {
			p.Section = strings.Join(parts[1:], "/")
		}
	}
	// An anonymous tab can outlive a login in another tab. Never speculate with account cookies.
	if !errors.Is(sessionErr, http.ErrNoCookie) && strings.Contains(r.Header.Get("Sec-Purpose"), "prefetch") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The instant search fragment needs only the resolved profile (ISSUE-107).
	if p.Profile != nil && p.Section == "search" && r.URL.Query().Get("partial") == "1" {
		h.serveSearchFragment(w, r, p)
		return
	}
	// The card image needs only the authorized profile, like the search fragment (ISSUE-099).
	if p.Profile != nil && p.Section == "rewind/card.png" {
		h.serveCard(w, r, p)
		return
	}
	all, err := h.store.ListListeningProfiles(r.Context())
	if err != nil {
		h.fail(w, r, p, 500)
		return
	}
	p.access = adminweb.AccessNavigation(p.identity.User, webassets.OwnProfile(p.identity.User, all), visited, "")
	// Both entry links use only destinations allowed by the read-route policy.
	destination := adminweb.SafeReturn(p.CurrentURL)
	p.access.LoginFor(destination)
	p.access.SignOutFor(destination)
	for _, profile := range all {
		// The share page offers only profiles this viewer can read; the others answer 404 (#64).
		if p.Section == "rewind/share" && admin.AuthorizeAction(p.identity.User, admin.ReadListening, &profile) != nil {
			continue
		}
		p.Profiles = append(p.Profiles, publicProfile(profile))
		p.SwitchLinks[profile.Slug] = switchURL(profile.Slug, r.URL.Path, r.URL.Query())
	}
	for _, name := range themeNames {
		p.Themes = append(p.Themes, ThemeOption{name, palettes[name]})
	}
	if p.Profile == nil {
		p.Selection = true
		p.Next = safeNext(r.URL.Query().Get("next"))
		h.render(w, r, p)
		return
	}
	// Renamed from koito-weekstart in ISSUE-111; the browser rewrites it on the next visit.
	if c, e := r.Cookie("tunetrail-weekstart"); e == nil {
		if n, e := strconv.Atoi(c.Value); e == nil && n >= 0 && n <= 6 {
			p.WeekStart = n
		}
	}
	// Favorites need the complete account navigation and prefetch policy.
	if p.Profile != nil && p.Section == "favorites" {
		h.serveFavorites(w, r, p)
		return
	}
	// Dispatch scoped media pages after resolving the profile.
	if len(parts) >= 2 && isMediaKind(parts[1]) {
		h.serveMedia(w, r, p, parts)
		return
	}
	// Rewind shares its summary service with the JSON API.
	if p.Section == "rewind" {
		h.serveRewind(w, r, p)
		return
	}
	if p.Section == "rewind/share" {
		h.serveShare(w, r, p)
		return
	}
	var queryErr error
	p.Options, p.Params, queryErr = webquery.HTML(r, p.Section == "home", h.options.ForcedTimezone)
	if queryErr != nil {
		h.fail(w, r, p, 400)
		return
	}
	// History links carry normalized supported filters, including calendar weeks.
	returnURL := *r.URL
	returnParams := cloneQuery(p.Params)
	for key, values := range returnParams {
		switch key {
		// ISSUE-368: view and order keep the history tab after a management action.
		case "period", "year", "month", "week", "page", "limit", "artist_id", "album_id", "track_id", "tz", "show_time", "group_by", "view", "order":
			if len(values) != 1 || values[0] == "" {
				returnParams.Del(key)
			}
		default:
			returnParams.Del(key)
		}
	}
	returnURL.RawQuery = returnParams.Encode()
	p.CurrentURL = returnURL.RequestURI()
	// Only filters supported by this list are accepted. Multiple media filters
	// retain the store's established precedence, rather than implying intersection.
	if !webquery.RankingFiltersAllowed(p.Section, p.Options) {
		h.fail(w, r, p, 400)
		return
	}
	p.Period = string(p.Options.Timeframe.Period)
	p.Timezone = p.Options.Timeframe.Timezone.String()
	ctx := r.Context()
	slug := p.Profile.Slug
	switch p.Section {
	case "home":
		// ISSUE-166: the home tab carries the profile name, never the Koito
		// brand; the shared head template appends the " - TuneTrail" suffix.
		p.Title = p.Profile.Name
		h.loadHome(ctx, &p)
	case "milestones":
		// The authorized details document evaluates permanent awards after a successful historical read.
		p.Title = translated(p.Locale, "milestones.title", "History achievements")
		milestoneNow := h.options.Now()
		p.Stats, err = listening.ReadStatsAt(ctx, h.store, db.Timeframe{Period: db.PeriodAllTime, Timezone: p.Options.Timeframe.Timezone}, milestoneNow)
		if err != nil {
			logger.FromContext(ctx).Err(err).Msg("HTML milestone statistics unavailable")
			p.Errors["stats"] = true
			p.Status = http.StatusServiceUnavailable
			err = nil
		} else {
			if awardErr := h.loadMilestones(ctx, &p, p.Options.Timeframe.Timezone, milestoneNow); awardErr != nil {
				p.Errors["awards"] = true
				p.Status = http.StatusServiceUnavailable
				logger.FromContext(ctx).Err(awardErr).Msg("HTML earned awards unavailable")
			}
		}
	case "chart/top/artists", "chart/top/albums", "chart/top/tracks", "chart/top/genres", "chart/top/decades", "chart/top/countries":
		kind := strings.TrimPrefix(p.Section, "chart/top/")
		p.Title = "Top " + strings.ToUpper(kind[:1]) + kind[1:]
		if metadataKind(kind) {
			err = h.loadMetadataRanking(ctx, &p, kind)
		} else {
			// ISSUE-093: comparable selections are resolved once, in the request
			// zone and handler clock, so both intervals share their boundary.
			cmp, comparable := db.ComparisonRanges(p.Options.Timeframe, h.options.Now())
			if comparable {
				p.Options.Timeframe = cmp.Current
			}
			p.Items, p.Pager, err = h.ranking(ctx, slug, kind, p.Options)
			if kind == "artists" {
				q := cloneQuery(p.Params)
				for _, key := range []string{"page", "limit", "artist_id", "album_id", "track_id"} {
					q.Del(key)
				}
				p.ObsessionsURL = queryURL("/"+slug+"/obsessions", q)
			}
			if err == nil && comparable {
				p.Comparison = h.compareRanking(ctx, kind, p.Options, cmp, p.Items, p.Locale)
			}
		}
	case "obsessions":
		// ISSUE-367: an artist view like chart/top/artists, under the same profile scope
		// and period selector; not in the main menu or the dock.
		p.Title = translated(p.Locale, "extras.phases.title", "Phases of obsession")
		var phases extras.Phases
		phases, err = h.readPhases(ctx, p.Options.Timeframe, h.options.Now())
		if err == nil {
			p.Obsessions = obsessionsView(p.Locale, phases)
		}
	case "search":
		p.Title = "Search"
		p.Search = strings.TrimSpace(r.URL.Query().Get("q"))
		if len([]rune(p.Search)) > 200 {
			h.fail(w, r, p, 400)
			return
		}
		p.Items, err = h.search(ctx, slug, p.Search)
	case "listens":
		p.Title = "Last Played"
		// ISSUE-368: the covers and sessions views share the period, filters and pager.
		var view, order string
		var valid bool
		if view, order, valid = historyView(p.Params, p.Options); !valid {
			h.fail(w, r, p, 400)
			return
		}
		p.HistoryView = view
		p.HistoryTabs = historyTabs(r.URL.Path, p.Params, p.Options, view, p.Locale)
		if view == historyViewSessions {
			err = h.loadSessionList(ctx, &p, r.URL.Path, order)
			break
		}
		opts := p.Options
		if view == historyViewCovers {
			// The covers wall has its own fixed page size; the per-page field is not shown.
			opts.Limit = coversPerPage
		}
		var result *db.PaginatedResponse[*models.Listen]
		result, err = h.store.GetListensPaginated(ctx, opts)
		if err == nil && view == historyViewCovers {
			p.Listens = h.listens(slug, result.Items, p.Options.Timeframe.Timezone, p.Locale)
			p.Pager = pageInfo(result.CurrentPage, result.TotalCount, result.HasNextPage)
			p.Covers = coverDays(p.Listens, h.options.Now(), p.Options.Timeframe.Timezone, p.Locale)
		} else if err == nil {
			p.Listens = h.listens(slug, result.Items, p.Options.Timeframe.Timezone, p.Locale)
			p.Pager = pageInfo(result.CurrentPage, result.TotalCount, result.HasNextPage)
			// ISSUE-095: a filtered list holds only part of the history, so a pause
			// between its rows says nothing about sessions.
			if o := p.Options; o.ArtistID == 0 && o.AlbumID == 0 && o.TrackID == 0 && o.EventID == "" {
				p.Sessions = h.loadSessions(ctx, p, result.Items)
			}
		}
	default:
		h.fail(w, r, p, 404)
		return
	}
	if err != nil {
		logger.FromContext(r.Context()).Err(err).Msgf("HTML %s read failed", p.Section)
		h.fail(w, r, p, 500)
		return
	}
	// Milestone details have no ranking, period selector or first-activity navigation reads.
	if p.Section == "milestones" {
		h.render(w, r, p)
		return
	}
	path := r.URL.Path
	if p.Section == "chart/top/tracks" {
		// Switching grouping keeps the current filters and starts at the first page.
		q := cloneQuery(p.Params)
		q.Del("page")
		q.Del("group_by")
		recordingURL := queryURL(path, q)
		q.Set("group_by", db.TrackByRelease)
		byRelease := p.Options.TrackGrouping == db.TrackByRelease
		p.TrackGroups = []TrackGroupLink{
			{Link: Link{Label: translated(p.Locale, "ranking.by_recording", "By recording"), URL: recordingURL}, Current: !byRelease},
			{Link: Link{Label: translated(p.Locale, "ranking.by_release", "By release"), URL: queryURL(path, q)}, Current: byRelease},
		}
	}
	if p.Pager.Current > 1 {
		q := cloneQuery(p.Params)
		q.Set("page", strconv.Itoa(p.Pager.Current-1))
		p.Pager.Previous = queryURL(path, q)
	}
	if p.Pager.Next != "" {
		q := cloneQuery(p.Params)
		q.Set("page", strconv.Itoa(p.Pager.Current+1))
		p.Pager.Next = queryURL(path, q)
	}
	for _, period := range []string{"day", "week", "month", "year", "all_time"} {
		q := cloneQuery(p.Params)
		for _, key := range []string{"year", "month", "week", "from", "to", "page"} {
			q.Del(key)
		}
		q.Set("period", period)
		p.Periods = append(p.Periods, PeriodLink{Key: period, Label: translated(p.Locale, "period."+period, period), URL: queryURL(path, q)})
	}
	p.DateRange = localizedRangeLabel(p.Locale, p.Options.Timeframe)
	first, firstErr := h.store.GetFirstListenUnix(ctx)
	if firstErr != nil && !errors.Is(firstErr, db.ErrNotFound) {
		logger.FromContext(r.Context()).Err(firstErr).Msg("HTML first activity failed")
	}
	now := h.options.Now().In(p.Options.Timeframe.Timezone)
	lower := now.Year()
	if firstErr == nil && first > 0 {
		lower = time.Unix(first, 0).In(p.Options.Timeframe.Timezone).Year()
	}
	for y := now.Year(); y >= lower && y >= 1; y-- {
		p.Years = append(p.Years, y)
	}
	h.render(w, r, p)
}

// basePage creates a neutral shell whose data never depends on a denied profile.
func (h *Pages) basePage(w http.ResponseWriter, r *http.Request) LivePage {
	p := LivePage{Page: Page{Locale: i18n.ViewOf(w), Theme: h.options.DefaultTheme, Version: version.Current, Live: true, ForcedTimezone: h.options.ForcedTimezone != nil, AutomaticNews: h.options.AutomaticNews, SwitchLinks: map[string]string{}}, CurrentURL: "/", Title: "Listening profiles", Section: "profiles", Status: 200, Errors: map[string]bool{}}
	if h.options.Sessions != nil {
		identity, err := adminweb.SessionIdentity(r, h.options.Sessions)
		if err == nil {
			p.identity = identity
		} else if !errors.Is(err, admin.ErrUnauthorized) {
			logger.FromContext(r.Context()).Error().Msg("session lookup failed")
		}
	}
	p.access = adminweb.AccessNavigation(p.identity.User, nil, nil, "")
	// Only the directory has a return URL in the neutral shell.
	if r.URL.Path == "/" {
		p.access.SignOutFor(adminweb.SafeReturn(r.URL.RequestURI()))
	}
	p.Admin = p.access.ManageCatalog
	return p
}

// NotFound serves the same neutral document for absent and unavailable HTML routes.
func (h *Pages) NotFound(w http.ResponseWriter, r *http.Request) {
	w = h.options.Languages.Wrap(w, r)
	h.fail(w, r, h.basePage(w, r), http.StatusNotFound)
}

func (h *Pages) render(w http.ResponseWriter, r *http.Request, p LivePage) {
	// Buffer localized documents and select cache policy by final status, never for admin forms.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	if p.Error != "" {
		key := map[int]string{400: "error.bad_request", 404: "error.not_found", 500: "error.internal"}[p.Status]
		if key != "" {
			p.Error = translated(p.Locale, key, p.Error)
			p.Title = p.Error
		}
	} else {
		key := map[string]string{"profiles": "page.profiles", "search": "page.search", "listens": "page.listens", "chart/top/artists": "page.top_artists", "chart/top/albums": "page.top_albums", "chart/top/tracks": "page.top_tracks", "chart/top/genres": "page.top_genres", "chart/top/decades": "page.top_decades", "chart/top/countries": "page.top_countries", "obsessions": "extras.phases.title"}[p.Section]
		if key != "" {
			p.Title = translated(p.Locale, key, p.Title)
		}
	}
	// Favorite markers follow the document's already-authorized profile context.
	if p.Profile != nil && p.Error == "" && p.Section != "favorites" && p.Section != "milestones" {
		if err := h.markFavorites(r.Context(), &p); err != nil {
			logger.FromContext(r.Context()).Err(err).Msg("Favorite markers unavailable")
			// Optional markers must never make the listening document unavailable.
		}
	}
	p.prepareActions()
	var b bytes.Buffer
	tmpl, err := localizedTemplates(h.templates, p.Locale)
	if err == nil {
		err = tmpl.ExecuteTemplate(&b, "page/live", p)
	}
	if err != nil {
		logger.FromContext(r.Context()).Err(err).Msg("HTML render failed")
		http.Error(w, "Unable to render page", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if p.Status == http.StatusOK {
		generation, err := uiGeneration()
		if err != nil {
			http.Error(w, "Unable to render page", 500)
			return
		}
		if p.identity.User == nil && (p.Profile == nil || !p.Profile.RequireLogin) {
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		w.Header().Set("X-TuneTrail-UI-Generation", generation)
		// Lets a page restored from the back/forward cache detect a login or logout.
		w.Header().Set("X-TuneTrail-Admin", strconv.FormatBool(p.Admin))
		w.Header().Set("X-TuneTrail-Signed-In", strconv.FormatBool(p.access.Account != nil))
		w.Header().Set("X-TuneTrail-Manage-Listening", strconv.FormatBool(p.access.ManageListening))
		if p.Profile != nil {
			w.Header().Set("X-TuneTrail-Timezone", p.Timezone)
			w.Header().Set("X-TuneTrail-Week-Start", strconv.Itoa(p.WeekStart))
		}
	}
	w.WriteHeader(p.Status)
	_, _ = b.WriteTo(w)
}
func (h *Pages) fail(w http.ResponseWriter, r *http.Request, p LivePage, status int) {
	// A generic 404 must not reflect profile or route data through the language form.
	if status == http.StatusNotFound {
		p.CurrentURL = "/"
		p.Profile, p.Profiles, p.Next = nil, nil, ""
		p.Media = nil
		p.Section, p.Timezone, p.WeekStart = "profiles", "", 0
		p.access = adminweb.AccessNavigation(p.identity.User, nil, nil, "")
		if p.Locale != nil {
			p.Locale.Return = "/"
		}
	}
	p.Status = status
	p.Error = http.StatusText(status)
	p.Title = p.Error
	h.render(w, r, p)
}
func pageInfo(page int32, count int64, next bool) Pager {
	p := Pager{Current: int(page), Count: count}
	if next {
		p.Next = "next"
	}
	return p
}
func (h *Pages) ranking(ctx context.Context, slug, kind string, o db.GetItemsOpts) ([]Item, Pager, error) {
	items := []Item{}
	switch kind {
	case "artists":
		r, e := h.store.GetTopArtistsPaginated(ctx, o)
		if e != nil {
			return nil, Pager{}, e
		}
		for _, v := range r.Items {
			items = append(items, artistItem(slug, v.Item, v.Rank))
		}
		return items, pageInfo(r.CurrentPage, r.TotalCount, r.HasNextPage), nil
	case "albums":
		r, e := h.store.GetTopAlbumsPaginated(ctx, o)
		if e != nil {
			return nil, Pager{}, e
		}
		for _, v := range r.Items {
			items = append(items, albumItem(slug, v.Item, v.Rank))
		}
		return items, pageInfo(r.CurrentPage, r.TotalCount, r.HasNextPage), nil
	case "tracks":
		r, e := h.store.GetTopTracksPaginated(ctx, o)
		if e != nil {
			return nil, Pager{}, e
		}
		for _, v := range r.Items {
			item := trackItem(slug, v.Item, v.Rank)
			// Release rows need a label to distinguish editions with the same track title.
			item.ShowRelease = o.TrackGrouping == db.TrackByRelease
			item.Release = v.Item.AlbumTitle
			items = append(items, item)
		}
		return items, pageInfo(r.CurrentPage, r.TotalCount, r.HasNextPage), nil
	}
	return nil, Pager{}, fmt.Errorf("unsupported ranking")
}
func (h *Pages) listens(slug string, items []*models.Listen, loc *time.Location, locale *i18n.View) []ListenView {
	out := make([]ListenView, 0, len(items))
	for _, v := range items {
		// The event ID disambiguates management links for same-second listens.
		out = append(out, ListenView{EventID: v.EventID, Item: Item{ID: v.Track.ID, Title: v.Track.Title, URL: mediaURL(slug, "track", v.Track.ID), Image: v.Track.Image, Artists: itemLinks(slug, v.Track.Artists)}, Time: v.Time.In(loc), Unix: v.Time.Unix(), Relative: localizedRelativeTime(locale, h.options.Now(), v.Time.In(loc))})
	}
	return out
}
func relativeTime(now, t time.Time) string {
	d := now.Sub(t)
	if d < time.Minute {
		return "just now"
	}
	if d >= 24*time.Hour {
		return t.Format("02/01/06 15:04")
	}
	n := int(d / time.Minute)
	unit := "minute"
	if n >= 60 {
		n /= 60
		unit = "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s ago", n, unit)
}

// localizedRelativeTime preserves the original elapsed-time thresholds.
func localizedRelativeTime(locale *i18n.View, now, t time.Time) string {
	if locale == nil {
		return relativeTime(now, t)
	}
	d := now.Sub(t)
	if d < time.Minute {
		return locale.T("time.just_now")
	}
	if d >= 24*time.Hour {
		return locale.Date(t) + t.Format(" 15:04")
	}
	if d >= time.Hour {
		return locale.Quantity("quantity.ago_hours", int64(d/time.Hour))
	}
	return locale.Quantity("quantity.ago_minutes", int64(d/time.Minute))
}

// localizedRangeLabel translates the interval shown on HTML pages (ISSUE-249).
// webquery.RangeLabel stays English because the JSON API returns it as range.label.
func localizedRangeLabel(locale *i18n.View, tf db.Timeframe) string {
	label := webquery.RangeLabel(tf)
	if locale == nil || locale.Tag != "pt-BR" {
		return label
	}
	from, to := db.TimeframeToTimeRange(tf)
	if from.IsZero() {
		return translated(locale, "period.all_time_range", label)
	}
	loc := tf.Timezone
	if loc == nil {
		loc = time.UTC
	}
	// Numeric dates avoid Go's English month abbreviations.
	format := func(t time.Time) string {
		t = t.In(loc)
		return locale.Date(t) + t.Format(" 15:04")
	}
	return format(from) + " – " + format(to)
}

// safeNext accepts only known legacy read destinations.
func safeNext(raw string) string {
	u, e := url.Parse(raw)
	if e != nil || !strings.HasPrefix(raw, "/") || u.IsAbs() || u.Host != "" || strings.HasPrefix(raw, "//") {
		return ""
	}
	p := strings.Trim(u.Path, "/")
	if p == "listens" || p == "rewind" || p == "chart/top/artists" || p == "chart/top/albums" || p == "chart/top/tracks" || p == "chart/top/genres" || p == "chart/top/decades" || p == "chart/top/countries" {
		return raw
	}
	parts := strings.Split(p, "/")
	if len(parts) == 2 && (parts[0] == "artist" || parts[0] == "album" || parts[0] == "track") {
		id, e := strconv.ParseInt(parts[1], 10, 32)
		if e == nil && id > 0 {
			return raw
		}
	}
	return ""
}
