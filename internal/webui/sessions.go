package webui

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
)

// Listening sessions are computed on every read and never stored (ISSUE-095).
const (
	// sessionGap is the longest silence that keeps two listens in the same session.
	sessionGap = 30 * time.Minute
	// sessionDurationCeiling discards absurd durations, which would glue sessions together.
	sessionDurationCeiling = 4 * time.Hour
	// sessionNeighbours bounds how far a session is followed beyond each edge of a page.
	sessionNeighbours = 500
)

// SessionView is one block of the history table.
type SessionView struct {
	Label, Facts string
	Notes        []string
	Listens      []ListenView
}

// listenSession covers the rows [First, Last] of a newest-first history slice.
type listenSession struct {
	First, Last int
	// Start and End are Unix seconds; both stay zero for undated listens.
	Start, End int64
	Undated    bool
}

// sessionSpan estimates when a listen started and ended.
func sessionSpan(r db.SessionListen) (start, end int64) {
	duration := r.Duration
	if duration < 0 || duration > int64(sessionDurationCeiling/time.Second) {
		duration = 0
	}
	start = r.ListenedAt
	// Spotify's extended history records when playback ended, not when it started.
	if r.Origin == "spotify_import" {
		start -= duration
	}
	return start, start + duration
}

// groupSessions splits rows given in history order (newest first) wherever the silence
// between one listen's start and everything heard before it exceeds sessionGap.
// Undated listens form their own group, without times.
func groupSessions(rows []db.SessionListen) []listenSession {
	var sessions []listenSession
	// Walk from the oldest listen so the running end is known.
	for i := len(rows) - 1; i >= 0; i-- {
		undated := rows[i].ListenedAt < db.DatedListenStart
		var start, end int64
		if !undated {
			start, end = sessionSpan(rows[i])
		}
		if n := len(sessions) - 1; n >= 0 && sessions[n].Undated == undated &&
			(undated || start-sessions[n].End <= int64(sessionGap/time.Second)) {
			current := &sessions[n]
			current.First = i
			if !undated {
				current.Start, current.End = min(current.Start, start), max(current.End, end)
			}
			continue
		}
		sessions = append(sessions, listenSession{First: i, Last: i, Start: start, End: end, Undated: undated})
	}
	slices.Reverse(sessions)
	return sessions
}

// loadSessions groups the listens of one history page, following the first and last
// sessions beyond the page. A failed read keeps the plain list.
func (h *Pages) loadSessions(ctx context.Context, p LivePage, items []*models.Listen) []SessionView {
	if len(items) == 0 {
		return nil
	}
	cursor := db.SessionListen{EventID: items[0].EventID, TrackID: items[0].Track.ID, ListenedAt: items[0].Time.Unix()}
	newer, err := h.store.GetSessionListens(ctx, cursor, true, sessionNeighbours)
	var older []db.SessionListen
	if err == nil {
		older, err = h.store.GetSessionListens(ctx, cursor, false, len(items)+sessionNeighbours)
	}
	if err != nil {
		logger.FromContext(ctx).Err(err).Msg("HTML listening sessions read failed")
		return nil
	}
	moreNewer, moreOlder := len(newer) == sessionNeighbours, len(older) == len(items)+sessionNeighbours
	slices.Reverse(newer)
	return buildSessionViews(append(newer, older...), p.Listens, sessionPage{
		Number: p.Pager.Current, HasNext: p.Pager.Next != "", MoreNewer: moreNewer, MoreOlder: moreOlder,
		Now: h.options.Now(), Location: p.Options.Timeframe.Timezone, Locale: p.Locale,
	})
}

// sessionPage describes the history page that the session headers belong to.
type sessionPage struct {
	Number  int
	HasNext bool
	// MoreNewer and MoreOlder report that the neighbour reads stopped at their limit.
	MoreNewer, MoreOlder bool
	Now                  time.Time
	Location             *time.Location
	Locale               *i18n.View
}

// buildSessionViews attaches the page rows to their sessions. rows holds the page rows
// plus their neighbours, newest first.
func buildSessionViews(rows []db.SessionListen, listens []ListenView, page sessionPage) []SessionView {
	sessions := groupSessions(rows)
	// Match by event ID: a listen written between the two reads must not shift the rows.
	owner := make(map[string]int, len(rows))
	for n, s := range sessions {
		for _, r := range rows[s.First : s.Last+1] {
			owner[r.EventID] = n
		}
	}
	onPage := make(map[string]bool, len(listens))
	for _, l := range listens {
		onPage[l.EventID] = true
	}
	var views []SessionView
	previous, from := -1, 0
	for i, l := range listens {
		n, found := owner[l.EventID]
		if !found {
			// A listen deleted meanwhile stays with the session above it.
			n = max(previous, 0)
		}
		if n != previous || len(views) == 0 {
			views = append(views, sessionView(sessions, n, rows, onPage, page))
			previous, from = n, i
		}
		// A slice of the page rows, not a copy: the renderer still adds management links.
		views[len(views)-1].Listens = listens[from : i+1]
	}
	return views
}

// sessionView writes the header of one session.
func sessionView(sessions []listenSession, n int, rows []db.SessionListen, onPage map[string]bool, page sessionPage) SessionView {
	if n >= len(sessions) {
		return SessionView{}
	}
	s := sessions[n]
	if s.Undated {
		return SessionView{Label: translated(page.Locale, "session.no_date", "No date")}
	}
	loc := page.Location
	if loc == nil {
		loc = time.UTC
	}
	start, end := time.Unix(s.Start, 0).In(loc), time.Unix(s.End, 0).In(loc)
	count := s.Last - s.First + 1
	truncated := s.First == 0 && page.MoreNewer || s.Last == len(rows)-1 && page.MoreOlder

	date := page.Locale.Date(start)
	if db.CivilDayKey(start).Equal(db.CivilDayKey(page.Now.In(loc))) {
		date = translated(page.Locale, "session.today", "Today")
	}
	view := SessionView{Label: date + " · " + start.Format("15:04")}
	if count > 1 {
		view.Label += " – " + end.Format("15:04")
		if days := int64(db.CivilDayKey(end).Sub(db.CivilDayKey(start)) / (24 * time.Hour)); days > 0 {
			view.Label += " " + page.Locale.Quantity("quantity.session_days", days)
		}
	}

	view.Facts = page.Locale.Quantity("quantity.session_tracks", int64(count))
	// Without a language catalog the count keeps its English unit.
	if page.Locale == nil {
		view.Facts += " tracks"
	}
	if truncated && page.Locale != nil {
		view.Facts = page.Locale.Format("session.at_least", map[string]any{"Count": page.Locale.Number(count)}, nil)
	}
	if length := sessionLength(s.End - s.Start); length != "" {
		if truncated {
			length += "+"
		}
		view.Facts += " · " + length
	}

	// Say where the rest of the session is when part of it is not on this page.
	if !onPage[rows[s.First].EventID] {
		key, fallback := "session.outside_view", "Includes listens outside this period · totals count the whole session"
		if page.Number > 1 {
			key, fallback = "session.on_previous_page", "Continues on the previous page · totals count the whole session"
		}
		view.Notes = append(view.Notes, translated(page.Locale, key, fallback))
	}
	if !onPage[rows[s.Last].EventID] {
		key, fallback := "session.outside_view", "Includes listens outside this period · totals count the whole session"
		if page.HasNext {
			key, fallback = "session.on_next_page", "Continues on the next page · totals count the whole session"
		}
		if note := translated(page.Locale, key, fallback); !slices.Contains(view.Notes, note) {
			view.Notes = append(view.Notes, note)
		}
	}
	return view
}

// sessionLength formats the clock span of a session, which is not the time listened.
func sessionLength(seconds int64) string {
	minutes := (seconds + 30) / 60
	switch {
	case minutes <= 0:
		return ""
	case minutes < 60:
		return strconv.FormatInt(minutes, 10) + " min"
	case minutes%60 == 0:
		return strconv.FormatInt(minutes/60, 10) + " h"
	}
	return strconv.FormatInt(minutes/60, 10) + " h " + strconv.FormatInt(minutes%60, 10) + " min"
}
