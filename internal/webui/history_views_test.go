package webui

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/stretchr/testify/require"
)

// TestHistoryView368 covers the validation of view and order and the fallbacks of filtered lists.
func TestHistoryView368(t *testing.T) {
	for _, tc := range []struct {
		query, view, order string
		ok                 bool
		opts               db.GetItemsOpts
	}{
		{"", "", "", true, db.GetItemsOpts{}},
		{"view=covers", "covers", "", true, db.GetItemsOpts{}},
		{"view=sessions&order=longest", "sessions", "longest", true, db.GetItemsOpts{}},
		{"view=covers&order=longest", "covers", "", true, db.GetItemsOpts{}},
		{"view=sessions", "", "", true, db.GetItemsOpts{ArtistID: 1}},
		{"view=covers", "covers", "", true, db.GetItemsOpts{AlbumID: 1}},
		{"view=covers", "", "", true, db.GetItemsOpts{EventID: "e"}},
		{"view=grid", "", "", false, db.GetItemsOpts{}},
		{"view=sessions&order=oldest", "", "", false, db.GetItemsOpts{}},
		{"view=covers&view=sessions", "", "", false, db.GetItemsOpts{}},
	} {
		q, _ := url.ParseQuery(tc.query)
		view, order, ok := historyView(q, tc.opts)
		require.Equal(t, tc.ok, ok, tc.query)
		if ok {
			require.Equal(t, tc.view, view, tc.query)
			require.Equal(t, tc.order, order, tc.query)
			// A dropped choice never reaches the links of the page.
			require.Equal(t, tc.view, q.Get("view"), tc.query)
			require.Equal(t, tc.order, q.Get("order"), tc.query)
		}
	}
	q := url.Values{"period": {"week"}, "page": {"3"}, "limit": {"20"}, "view": {"sessions"}, "order": {"longest"}}
	tabs := historyTabs("/a/listens", q, db.GetItemsOpts{}, "sessions", nil)
	require.Equal(t, []TrackGroupLink{
		{Link: Link{Label: "List", URL: "/a/listens?period=week"}},
		{Link: Link{Label: "Covers", URL: "/a/listens?period=week&view=covers"}},
		{Link: Link{Label: "Sessions", URL: "/a/listens?period=week&view=sessions"}, Current: true},
	}, tabs)
	require.Len(t, historyTabs("/a/listens", q, db.GetItemsOpts{TrackID: 1}, "", nil), 2)
	require.Empty(t, historyTabs("/a/listens", q, db.GetItemsOpts{EventID: "e"}, "", nil))
}

// TestGroupPeriodSessions368 keeps the sessions that touch the period, whole, with the rows of the
// period marked, and drops the ones made only of neighbours.
func TestGroupPeriodSessions368(t *testing.T) {
	base := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	// Newest first: a neighbour session at +200, a border session from +60 to +100 whose first
	// row is a neighbour, and an old neighbour session at -100.
	rows := sessionRows(base, [2]int{200, 3}, [2]int{100, 3}, [2]int{80, 3}, [2]int{60, 3}, [2]int{-100, 3})
	got := groupPeriodSessions(rows, 2, 4, false, true)
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].First)
	require.Equal(t, 3, got[0].Last)
	require.Equal(t, 2, got[0].inFirst)
	require.Equal(t, 3, got[0].inLast)
	require.False(t, got[0].cut)
	// A session that reaches the end of a neighbour read stopped at its limit is a lower bound.
	got = groupPeriodSessions(rows[:4], 2, 4, false, true)
	require.True(t, got[0].cut)
}

// TestBusiestStretch368 checks the rolling 30 days and the monthly bins that hold the peak.
func TestBusiestStretch368(t *testing.T) {
	day := int64(24 * 60 * 60)
	start := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC).Unix()
	listens := []int64{start, start + 10*day, start + 29*day, start + 30*day, start + 31*day, start + 32*day}
	count, from := busiestStretch(listens)
	// Days 10 to 32 hold five plays in less than 30 days; days 0 to 29 hold only three.
	require.Equal(t, 5, count)
	require.Equal(t, start+10*day, from)

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	bins, size, first := monthlySeries(listens, from, now)
	require.Equal(t, 1, size)
	require.Equal(t, monthIndex(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)), first)
	require.Len(t, bins, 24)
	require.Equal(t, []int{4, 2}, bins[:2])

	// A long history starts five months before the busiest stretch and groups by quarter.
	old := time.Date(2016, 6, 1, 12, 0, 0, 0, time.UTC).Unix()
	bins, size, first = monthlySeries([]int64{old, start}, start, now)
	require.Equal(t, monthIndex(time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)), first)
	require.Equal(t, 1, size)
	require.Len(t, bins, 29)
	bins, size, _ = monthlySeries([]int64{old, old + day}, old, now)
	require.Equal(t, 12, size)
	require.Equal(t, 2, bins[0])
	require.Len(t, bins, 11)
}

// TestHistoryViewsPages368 renders the three views of real history pages.
func TestHistoryViewsPages368(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Languages: catalog})
	require.NoError(t, err)

	list := pageRequest(h, "/alpha/listens?period=all_time").Body.String()
	require.Contains(t, list, `class="underline-tabs history-tabs"`)
	require.Contains(t, list, `href="/alpha/listens?period=all_time&amp;view=covers"`)
	require.Contains(t, list, `class="listen-session"`)

	covers := pageRequest(h, "/alpha/listens?period=all_time&view=covers")
	require.Equal(t, 200, covers.Code)
	body := covers.Body.String()
	require.Equal(t, 3, strings.Count(body, `loading="lazy" decoding="async" data-cover><span class="sr-only">`))
	require.Contains(t, body, `width="52" height="52"`)
	require.NotContains(t, body, `class="cover-days"`)
	require.Contains(t, body, `class="cover-day-title"`)
	require.NotContains(t, body, `name="limit"`)
	require.Contains(t, body, `<input type="hidden" name="view" value="covers">`)
	// The period links keep the view.
	require.Contains(t, body, `period=week&amp;view=covers`)
	require.NotContains(t, body, "Exclusive Beta Track")

	sessions := pageRequest(h, "/alpha/listens?period=all_time&view=sessions").Body.String()
	require.Equal(t, 1, strings.Count(sessions, `class="card session-card"`))
	require.Contains(t, sessions, "3 tracks")
	require.Contains(t, sessions, "<details>")
	require.Contains(t, sessions, `aria-current="page">Most recent</a>`)
	require.NotContains(t, sessions, "Exclusive Beta Track")
	longest := pageRequest(h, "/alpha/listens?period=all_time&view=sessions&order=longest").Body.String()
	require.Contains(t, longest, `aria-current="page">Longest</a>`)

	// Filtered lists keep the covers and fall back from sessions to the list.
	filtered := pageRequest(h, "/alpha/listens?period=all_time&artist_id=1&view=sessions").Body.String()
	require.Contains(t, filtered, `class="listens"`)
	// The profile switcher keeps the view, which is valid on the unfiltered page of another
	// profile; no link of this page asks for sessions of a filtered list.
	require.NotContains(t, filtered, "artist_id=1&amp;view=sessions")
	require.NotContains(t, filtered, "session-orders")
	for _, path := range []string{"/alpha/listens?view=grid", "/alpha/listens?view=sessions&order=oldest"} {
		require.Equal(t, 400, pageRequest(h, path).Code, path)
	}

	// A single listen is not a session: it is counted in the note instead.
	single := pageRequest(h, fmt.Sprintf("/alpha/listens?view=sessions&year=%d", time.Now().Year()-5)).Body.String()
	require.Contains(t, single, "No session of two or more tracks in this period.")
	require.NoError(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,'lonely')`, time.Now().AddDate(0, 0, -3).Unix()))
	note := pageRequest(h, "/alpha/listens?period=all_time&view=sessions").Body.String()
	require.Contains(t, note, "1 listen played alone")
}

// TestVanishedArtistsHome368 renders the vanished artists inside the rediscovery section, with an
// accessible chart, and leaves them out when the owner hides the section.
func TestVanishedArtistsHome368(t *testing.T) {
	s := pageStore(t)
	old := time.Now().AddDate(0, -8, 0)
	for _, q := range []string{
		`INSERT INTO artists(id) VALUES(3)`,
		`INSERT INTO artist_aliases VALUES(3,'Faded Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(3,0)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(30,3,120)`,
		`INSERT INTO track_aliases VALUES(30,'Faded Song','User',1)`,
		`INSERT INTO artist_tracks VALUES(3,30,1)`,
	} {
		require.NoError(t, s.Exec(q))
	}
	for i := range 12 {
		require.NoError(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,30,?,?)`, old.Unix()-int64(i)*3600, fmt.Sprintf("faded-%d", i)))
	}
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Languages: catalog})
	require.NoError(t, err)
	page := pageRequest(h, "/alpha?period=week").Body.String()
	section := page[strings.Index(page, `<section class="rediscovery">`):]
	section = section[:strings.Index(section, "</section>")]
	for _, want := range []string{"Artists that vanished", `href="/alpha/artist/3"`, "Faded Artist", "12 plays in 30 days from",
		"months of silence", `role="img"`, "<title id=\"vanished-3-t\">Plays of Faded Artist over time</title>", `class="peak"`} {
		require.Contains(t, section, want)
	}
	// Beta never heard the artist, so nothing of alpha leaks into its page.
	require.NotContains(t, pageRequest(h, "/beta").Body.String(), "Faded Artist")
	// Hiding the section on the Home hides the artists too (ISSUE-359).
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET home_hidden='rediscovery' WHERE id=1`))
	require.NotContains(t, pageRequest(h, "/alpha?period=week").Body.String(), `class="rediscovery"`)
}
