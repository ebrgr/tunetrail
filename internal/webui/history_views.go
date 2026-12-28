package webui

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
)

// The history page has three views of the same listens, chosen by ordinary GET links (ISSUE-368).
const (
	historyViewList     = ""
	historyViewCovers   = "covers"
	historyViewSessions = "sessions"
	// sessionOrderLongest sorts the sessions view by clock span; the default is the newest first.
	sessionOrderLongest = "longest"
	// coversPerPage bounds the covers wall so that one page never holds more images than this.
	coversPerPage = 600
	// sessionsPerPage is the number of session cards on one page.
	sessionsPerPage = 12
	// sessionMinTracks keeps single listens out of the session cards; they are counted apart.
	sessionMinTracks = 2
	// sessionCardRows bounds the listens read and listed inside one card.
	sessionCardRows = 200
	// sessionCovers is the number of stacked covers on a card.
	sessionCovers = 3
)

// CoverDay is one civil day of the covers view, newest first.
type CoverDay struct {
	ID, Label, Plays string
	// Next is the anchor of the following day on the same page, for keyboard skipping.
	Next    string
	Listens []ListenView
}

// SessionCard is one listening session of the sessions view.
type SessionCard struct {
	ID, Label, Artists, Length, Tracks string
	Notes                              []string
	Covers                             []models.ImageList
	// Ticks are the horizontal positions of each play, from 0 to 100, for a decorative strip.
	Ticks   []string
	Listens []SessionTrack
	// More counts the listens of the period that the card does not list.
	More int
}

// SessionTrack is one row inside an open session card.
type SessionTrack struct {
	Clock, Duration string
	Item            Item
}

// SessionList is the sessions view of the history page.
type SessionList struct {
	Orders                  []TrackGroupLink
	Sessions, Plays, Clock  string
	Cards                   []SessionCard
	Isolated                int64
	IsolatedNote            string
	Empty, Longest          bool
	sessionsCount, playsSum int64
}

// historyView validates the view and order parameters. A view that makes no sense for a filtered
// list falls back to the plain list, and the parameter is dropped from the page links.
func historyView(params url.Values, o db.GetItemsOpts) (view, order string, ok bool) {
	if len(params["view"]) > 1 || len(params["order"]) > 1 {
		return "", "", false
	}
	view, order = params.Get("view"), params.Get("order")
	switch view {
	case historyViewList, historyViewCovers, historyViewSessions:
	default:
		return "", "", false
	}
	switch order {
	case "", sessionOrderLongest:
	default:
		return "", "", false
	}
	// A management lookup of one event is always the plain list.
	if o.EventID != "" {
		view = historyViewList
	}
	// ISSUE-095: a filtered list holds only part of the history, so its pauses say nothing
	// about sessions.
	if view == historyViewSessions && (o.ArtistID != 0 || o.AlbumID != 0 || o.TrackID != 0) {
		view = historyViewList
	}
	if view != historyViewSessions {
		order = ""
	}
	if view == historyViewList {
		params.Del("view")
	}
	if order == "" {
		params.Del("order")
	}
	return view, order, true
}

// historyTabs links the three views. Each tab keeps the period and filters and starts at the
// first page, since a page of the list is not a page of the covers wall.
func historyTabs(path string, params url.Values, o db.GetItemsOpts, current string, locale *i18n.View) []TrackGroupLink {
	if o.EventID != "" {
		return nil
	}
	tabs := []struct{ view, key, fallback string }{
		{historyViewList, "history.view.list", "List"},
		{historyViewCovers, "history.view.covers", "Covers"},
		{historyViewSessions, "history.view.sessions", "Sessions"},
	}
	var out []TrackGroupLink
	for _, tab := range tabs {
		if tab.view == historyViewSessions && (o.ArtistID != 0 || o.AlbumID != 0 || o.TrackID != 0) {
			continue
		}
		q := cloneQuery(params)
		for _, key := range []string{"page", "limit", "order", "view"} {
			q.Del(key)
		}
		if tab.view != historyViewList {
			q.Set("view", tab.view)
		}
		out = append(out, TrackGroupLink{Link: Link{Label: translated(locale, tab.key, tab.fallback), URL: queryURL(path, q)}, Current: tab.view == current})
	}
	return out
}

// coverDays groups the listens of one covers page by civil day in the request time zone.
func coverDays(listens []ListenView, now time.Time, loc *time.Location, locale *i18n.View) []CoverDay {
	var days []CoverDay
	today := db.CivilDayKey(now.In(loc))
	for _, l := range listens {
		key := db.CivilDayKey(l.Time.In(loc))
		if n := len(days); n == 0 || days[n-1].ID != "day-"+key.Format("2006-01-02") {
			label := locale.Date(l.Time.In(loc))
			if key.Equal(today) {
				label = translated(locale, "session.today", "Today")
			}
			days = append(days, CoverDay{ID: "day-" + key.Format("2006-01-02"), Label: label})
		}
		days[len(days)-1].Listens = append(days[len(days)-1].Listens, l)
	}
	for i := range days {
		days[i].Plays = locale.Quantity("quantity.plays", int64(len(days[i].Listens)))
		if i+1 < len(days) {
			days[i].Next = days[i+1].ID
		}
	}
	return days
}

// periodSession is one session of the sessions view, with the indices of its rows.
type periodSession struct {
	listenSession
	// inFirst and inLast bound the rows of the session that are inside the period.
	inFirst, inLast int
	// cut reports that a neighbour read stopped inside the session.
	cut bool
}

// groupPeriodSessions groups the rows of the period with their neighbours and keeps the sessions
// that hold at least one row of the period. rows is newest first; the period rows are
// rows[lo:hi]. It reuses groupSessions, so the rule is the one of the history page.
func groupPeriodSessions(rows []db.SessionListen, lo, hi int, moreNewer, moreOlder bool) []periodSession {
	var out []periodSession
	for _, s := range groupSessions(rows) {
		first, last := max(s.First, lo), min(s.Last, hi-1)
		if s.Undated || first > last {
			continue
		}
		cut := s.First == 0 && moreNewer || s.Last == len(rows)-1 && moreOlder
		out = append(out, periodSession{listenSession: s, inFirst: first, inLast: last, cut: cut})
	}
	return out
}

// loadSessionList fills the sessions view. It reads the light rows of the whole period once,
// plus up to sessionNeighbours rows beyond each edge so that border sessions are complete, then
// reads display rows only for the cards of the page.
func (h *Pages) loadSessionList(ctx context.Context, p *LivePage, path, order string) error {
	now := h.options.Now()
	loc := p.Options.Timeframe.Timezone
	if loc == nil {
		loc = time.UTC
	}
	t1, t2 := db.TimeframeToTimeRangeAt(p.Options.Timeframe, now)
	from, to := max(t1.Unix(), db.DatedListenStart), t2.Unix()
	rows, err := h.store.GetPeriodSessionListens(ctx, from, to, false, 0)
	if err != nil {
		return err
	}
	var newer, older []db.SessionListen
	if len(rows) > 0 {
		if newer, err = h.store.GetPeriodSessionListens(ctx, to+1, 1<<62, true, sessionNeighbours); err != nil {
			return err
		}
		if older, err = h.store.GetPeriodSessionListens(ctx, db.DatedListenStart, from-1, false, sessionNeighbours); err != nil {
			return err
		}
	}
	moreNewer, moreOlder := len(newer) == sessionNeighbours, len(older) == sessionNeighbours
	slices.Reverse(newer)
	lo, hi := len(newer), len(newer)+len(rows)
	all := append(append(newer, rows...), older...)
	sessions := groupPeriodSessions(all, lo, hi, moreNewer, moreOlder)

	view := &SessionList{Longest: order == sessionOrderLongest}
	var cards []periodSession
	var clock int64
	for _, s := range sessions {
		if s.Last-s.First+1 < sessionMinTracks {
			view.Isolated++
			continue
		}
		cards = append(cards, s)
		view.playsSum += int64(s.inLast - s.inFirst + 1)
		clock += s.End - s.Start
	}
	view.sessionsCount = int64(len(cards))
	if view.Longest {
		// Ties keep the newest session first, so a page never changes between two reads.
		slices.SortStableFunc(cards, func(a, b periodSession) int {
			if d := (b.End - b.Start) - (a.End - a.Start); d != 0 {
				return int(max(min(d, 1), -1))
			}
			return int(max(min(b.Start-a.Start, 1), -1))
		})
	}

	// Two order links, like the grouping links of the track ranking.
	q := cloneQuery(p.Params)
	q.Del("page")
	q.Del("order")
	recent := queryURL(path, q)
	q.Set("order", sessionOrderLongest)
	view.Orders = []TrackGroupLink{
		{Link: Link{Label: translated(p.Locale, "session.order.recent", "Most recent"), URL: recent}, Current: !view.Longest},
		{Link: Link{Label: translated(p.Locale, "session.order.longest", "Longest"), URL: queryURL(path, q)}, Current: view.Longest},
	}
	view.Sessions = p.Locale.Quantity("quantity.sessions", view.sessionsCount)
	view.Plays = p.Locale.Quantity("quantity.plays", view.playsSum)
	view.Clock = sessionLength(clock)
	if view.Isolated > 0 {
		view.IsolatedNote = p.Locale.Format("session.isolated", map[string]any{"Count": p.Locale.Number(view.Isolated)}, view.Isolated)
	}

	page := max(p.Options.Page, 1)
	start := min((page-1)*sessionsPerPage, len(cards))
	end := min(start+sessionsPerPage, len(cards))
	p.Pager = pageInfo(int32(page), int64(len(cards)), end < len(cards)) //nolint:gosec // internal/webquery bounds the page to 32 bits
	view.Empty = len(cards) == 0
	for i, s := range cards[start:end] {
		card, err := h.sessionCard(ctx, p, all, s, now, loc)
		if err != nil {
			return err
		}
		card.ID = "session-" + strconv.Itoa(start+i+1)
		view.Cards = append(view.Cards, card)
	}
	p.SessionList = view
	return nil
}

// sessionCard reads the display rows of one session, restricted to the period, and writes its
// header like the history page does.
func (h *Pages) sessionCard(ctx context.Context, p *LivePage, rows []db.SessionListen, s periodSession, now time.Time, loc *time.Location) (SessionCard, error) {
	// The period rows of one session are contiguous in time, so one interval selects them.
	opts := p.Options
	opts.Page, opts.Limit = 1, sessionCardRows
	opts.Timeframe = db.Timeframe{From: time.Unix(rows[s.inLast].ListenedAt, 0), To: time.Unix(rows[s.inFirst].ListenedAt, 0), Timezone: loc, Resolved: true}
	result, err := h.store.GetListensPaginated(ctx, opts)
	if err != nil {
		return SessionCard{}, err
	}
	listens := h.listens(p.Profile.Slug, result.Items, loc, p.Locale)
	view := sessionView([]listenSession{s.listenSession}, 0, rows, onPageRows(rows, s), sessionPage{
		MoreNewer: s.cut, MoreOlder: s.cut, Now: now, Location: loc, Locale: p.Locale,
	})
	card := SessionCard{Label: view.Label, Notes: view.Notes}
	card.Tracks, card.Length, _ = strings.Cut(view.Facts, " · ")
	card.More = int(result.TotalCount) - len(listens)
	span := s.End - s.Start
	seen := map[models.ImageList]bool{}
	counts := map[string]int{}
	var names []string
	for _, l := range listens {
		row := SessionTrack{Clock: l.Time.Format("15:04"), Item: l.Item}
		if item := result.Items[len(card.Listens)]; item.Track.Duration != nil {
			row.Duration = trackDuration(*item.Track.Duration)
		}
		card.Listens = append(card.Listens, row)
		if len(card.Covers) < sessionCovers && !seen[l.Item.Image] {
			seen[l.Item.Image] = true
			card.Covers = append(card.Covers, l.Item.Image)
		}
		for _, a := range l.Item.Artists {
			if counts[a.Label] == 0 {
				names = append(names, a.Label)
			}
			counts[a.Label]++
		}
		x := 50.0
		if span > 0 {
			x = float64(l.Unix-s.Start) / float64(span) * 100
		}
		card.Ticks = append(card.Ticks, strconv.FormatFloat(min(max(x, 0), 99.5), 'f', 1, 64))
	}
	// The most heard artists of the session lead; ties keep the order of the newest play.
	slices.SortStableFunc(names, func(a, b string) int { return counts[b] - counts[a] })
	card.Artists = sessionArtists(names, p.Locale)
	return card, nil
}

// onPageRows marks the rows of a session that fall inside the period, so that sessionView
// writes the "outside this period" note when the session extends beyond it.
func onPageRows(rows []db.SessionListen, s periodSession) map[string]bool {
	marked := map[string]bool{}
	for i := s.First; i <= s.Last; i++ {
		rows[i].EventID = "row-" + strconv.Itoa(i)
		if i >= s.inFirst && i <= s.inLast {
			marked[rows[i].EventID] = true
		}
	}
	return marked
}

// sessionArtists names the two most heard artists and counts the others.
func sessionArtists(names []string, locale *i18n.View) string {
	if len(names) <= 2 {
		return strings.Join(names, ", ")
	}
	more := int64(len(names) - 2)
	return locale.Format("session.more_artists", map[string]any{"Names": strings.Join(names[:2], ", "), "Count": locale.Number(more)}, more)
}

// trackDuration writes a duration in seconds as m:ss or h:mm:ss.
func trackDuration(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	h, m, s := seconds/3600, seconds/60%60, seconds%60
	pad := func(n int64) string { return strconv.FormatInt(n/10, 10) + strconv.FormatInt(n%10, 10) }
	if h > 0 {
		return strconv.FormatInt(h, 10) + ":" + pad(m) + ":" + pad(s)
	}
	return strconv.FormatInt(m, 10) + ":" + pad(s)
}
