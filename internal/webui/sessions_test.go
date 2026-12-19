package webui

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/stretchr/testify/require"
)

// sessionRows builds newest-first rows from (minute offset, duration in minutes) pairs.
func sessionRows(base time.Time, pairs ...[2]int) []db.SessionListen {
	rows := make([]db.SessionListen, 0, len(pairs))
	for i, p := range pairs {
		rows = append(rows, db.SessionListen{EventID: "e" + strconv.Itoa(i), ListenedAt: base.Add(time.Duration(p[0]) * time.Minute).Unix(), Duration: int64(p[1] * 60)})
	}
	return rows
}

// TestGroupSessions095 covers the pause rule and the way each listen's span is estimated.
func TestGroupSessions095(t *testing.T) {
	base := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	at := func(minute int) int64 { return base.Add(time.Duration(minute) * time.Minute).Unix() }
	spotify := sessionRows(base, [2]int{50, 40}, [2]int{0, 4})
	spotify[0].Origin = "spotify_import"
	undated := append(sessionRows(base, [2]int{0, 3}), db.SessionListen{EventID: "u1", ListenedAt: 60}, db.SessionListen{EventID: "u0", ListenedAt: 0})
	for _, tc := range []struct {
		name string
		rows []db.SessionListen
		want []listenSession
	}{
		{"empty", nil, nil},
		{"silence of exactly 30 minutes continues", sessionRows(base, [2]int{34, 4}, [2]int{0, 4}), []listenSession{{First: 0, Last: 1, Start: at(0), End: at(38)}}},
		{"one second more starts a session", []db.SessionListen{{ListenedAt: at(34) + 1, Duration: 240}, {ListenedAt: at(0), Duration: 240}},
			[]listenSession{{First: 0, Last: 0, Start: at(34) + 1, End: at(38) + 1}, {First: 1, Last: 1, Start: at(0), End: at(4)}}},
		{"missing duration measures start to start", sessionRows(base, [2]int{31, 0}, [2]int{0, 0}),
			[]listenSession{{First: 0, Last: 0, Start: at(31), End: at(31)}, {First: 1, Last: 1, Start: at(0), End: at(0)}}},
		{"absurd duration is ignored", sessionRows(base, [2]int{120, 3}, [2]int{0, 600}),
			[]listenSession{{First: 0, Last: 0, Start: at(120), End: at(123)}, {First: 1, Last: 1, Start: at(0), End: at(0)}}},
		{"a long listen covers a later short one", sessionRows(base, [2]int{80, 3}, [2]int{5, 3}, [2]int{0, 60}),
			[]listenSession{{First: 0, Last: 2, Start: at(0), End: at(83)}}},
		{"spotify import is timed at the end", spotify, []listenSession{{First: 0, Last: 1, Start: at(0), End: at(50)}}},
		{"undated listens share one group", undated, []listenSession{{First: 0, Last: 0, Start: at(0), End: at(3)}, {First: 1, Last: 2, Undated: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, groupSessions(tc.rows)) })
	}
}

// TestSessionViews095 checks the headers at page edges, across midnight and in pt-BR.
func TestSessionViews095(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	view := func(tag string) *i18n.View {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Language", tag)
		return catalog.Resolve(r)
	}
	english, portuguese := view("en"), view("pt-BR")
	base := time.Date(2026, 3, 10, 23, 50, 0, 0, time.UTC)
	// Four listens of one session that starts before midnight; the page holds the middle two.
	rows := sessionRows(base, [2]int{24, 4}, [2]int{16, 4}, [2]int{8, 4}, [2]int{0, 4})
	listens := []ListenView{{EventID: "e1"}, {EventID: "e2"}}
	page := sessionPage{Number: 2, HasNext: true, Now: base.AddDate(0, 0, 5), Location: time.UTC, Locale: english}
	views := buildSessionViews(rows, listens, page)
	require.Len(t, views, 1)
	require.Equal(t, "03/10/2026 · 23:50 – 00:18 (+1 day)", views[0].Label)
	require.Equal(t, "4 tracks · 28 min", views[0].Facts)
	require.Equal(t, []string{"Continues on the previous page · totals count the whole session", "Continues on the next page · totals count the whole session"}, views[0].Notes)
	require.Len(t, views[0].Listens, 2)

	// On the first and last page the hidden listens are outside the period, reported once.
	page.Number, page.HasNext, page.Locale = 1, false, portuguese
	views = buildSessionViews(rows, listens, page)
	require.Equal(t, []string{"Inclui escutas fora deste período · os totais contam a sessão inteira"}, views[0].Notes)
	require.Equal(t, "4 faixas · 28 min", views[0].Facts)

	// A neighbour read that stopped at its limit marks the totals as a lower bound.
	page.MoreOlder = true
	require.Equal(t, "4+ faixas · 28 min+", buildSessionViews(rows, listens, page)[0].Facts)

	// One listen without duration shows its start only; today is named.
	one := sessionRows(base, [2]int{0, 0})
	page = sessionPage{Number: 1, Now: base, Location: time.UTC, Locale: english}
	views = buildSessionViews(one, []ListenView{{EventID: "e0"}}, page)
	require.Equal(t, SessionView{Label: "Today · 23:50", Facts: "1 track", Listens: []ListenView{{EventID: "e0"}}}, views[0])

	// Undated listens carry a plain label, and times follow the requested zone.
	undated := []db.SessionListen{{EventID: "u", ListenedAt: 0}}
	require.Equal(t, "No date", buildSessionViews(undated, []ListenView{{EventID: "u"}}, page)[0].Label)
	page.Location = time.FixedZone("UTC-3", -3*3600)
	require.Equal(t, "Today · 20:50", buildSessionViews(one, []ListenView{{EventID: "e0"}}, page)[0].Label)

	for seconds, want := range map[int64]string{0: "", 29: "", 240: "4 min", 3600: "1 h", 6420: "1 h 47 min"} {
		require.Equal(t, want, sessionLength(seconds), seconds)
	}
}

// TestHistorySessions095 renders real history pages: only the unfiltered list is grouped.
func TestHistorySessions095(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(s, Options{Languages: catalog})
	require.NoError(t, err)
	body := pageRequest(h, "/alpha/listens?period=all_time").Body.String()
	require.Equal(t, 1, strings.Count(body, `class="listen-session"`))
	require.Contains(t, body, "3 tracks")
	// A page boundary inside the session keeps the whole totals.
	body = pageRequest(h, "/alpha/listens?period=all_time&limit=1&page=2").Body.String()
	require.Contains(t, body, "3 tracks")
	require.Contains(t, body, "Continues on the previous page")
	require.Contains(t, body, "Continues on the next page")
	for _, path := range []string{"/alpha/listens?period=all_time&track_id=1", "/alpha/listens?period=all_time&album_id=1",
		"/alpha/listens?period=all_time&artist_id=1", "/alpha", "/alpha/track/1"} {
		w := pageRequest(h, path)
		require.Equal(t, 200, w.Code, path)
		require.NotContains(t, w.Body.String(), "listen-session", path)
		require.Contains(t, w.Body.String(), `class="listens"`, path)
	}
}
