package webui

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/httpx"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/milestones"
	"github.com/stretchr/testify/require"
)

// milestoneStore303 observes historical reads independently of all optional Home reads.
type milestoneStore303 struct {
	*sqlite.Sqlite
	facts         db.HistoricalStats
	failed        bool
	profiles      []int32
	zones         []string
	feedbackReads int
	awardReads    int
	awardFailure  bool
}

// ReadHistoricalStats fixes only the already-composed historical panel seam.
func (s *milestoneStore303) ReadHistoricalStats(ctx context.Context, loc *time.Location, now time.Time) (db.HistoricalStats, error) {
	s.profiles = append(s.profiles, db.ProfileID(ctx))
	s.zones = append(s.zones, loc.String())
	if s.failed {
		return db.HistoricalStats{}, errors.New("fixture historical stats unavailable")
	}
	if db.ProfileID(ctx) != 1 {
		return db.HistoricalStats{}, nil
	}
	return s.facts, nil
}

// ProfileAwards supplies stable fictional earned dates independently of current progress.
func (s *milestoneStore303) ProfileAwards(ctx context.Context, loc *time.Location, now time.Time, count int64, rules []db.AchievementRule) ([]db.ProfileAward, error) {
	s.awardReads++
	if s.awardFailure {
		return nil, errors.New("fictional awards unavailable")
	}
	if db.ProfileID(ctx) != 1 {
		return nil, nil
	}
	var rows []db.ProfileAward
	stats := listening.Stats{ListenCount: s.facts.ListenCount, TrackCount: s.facts.TrackCount, ArtistCount: s.facts.ArtistCount, AlbumCount: s.facts.AlbumCount, MinutesListened: s.facts.SecondsListened / 60, DaysActive: s.facts.DaysActive, LongestStreak: s.facts.LongestStreak}
	for _, group := range milestones.Evaluate(stats).Groups {
		for _, level := range group.Levels {
			if level.Reached {
				at := int64(1704067200)
				if group.ID == "plays" {
					at += 200
				}
				if group.ID == "days" {
					at += 100
				}
				rows = append(rows, db.ProfileAward{ID: level.ID, EarnedAt: at})
			}
		}
	}
	if s.facts.ListenCount >= 1000 {
		rows = append(rows, db.ProfileAward{ID: "track:1:gold", Kind: "track", Tier: "gold", EntityID: 1, RouteID: 1, Name: "Fictional song <test>", PlaysAtAward: 250, EarnedAt: 1706745600}, db.ProfileAward{ID: "album:1:platinum", Kind: "album", Tier: "platinum", EntityID: 1, RouteID: 1, Name: "Fictional record", PlaysAtAward: 750, EarnedAt: 1706659200})
	}
	return rows, nil
}

// RecordingFeedback proves that the collection does not read favorites.
func (s *milestoneStore303) RecordingFeedback(ctx context.Context) ([]db.RecordingFeedback, error) {
	s.feedbackReads++
	return s.Sqlite.RecordingFeedback(ctx)
}

// TestMilestoneDocuments303 covers periods, errors, hidden sections and profile boundaries.
func TestMilestoneDocuments303(t *testing.T) {
	s := pageStore(t)
	store := &milestoneStore303{Sqlite: s, facts: db.HistoricalStats{ListenCount: 1248, TrackCount: 386, AlbumCount: 48, ArtistCount: 72, SecondsListened: 4236 * 60, DaysActive: 46, LongestStreak: 9, FirstUnix: 1704067200, HasFirst: true}}
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := NewHandler(store, Options{Languages: catalog, Now: func() time.Time { return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) }})
	require.NoError(t, err)
	request := func(method, path, lang string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if lang != "" {
			r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	markers := regexp.MustCompile(`data-milestone="([^"]+)"`)
	for _, period := range []string{"day", "week", "month", "year", "all_time"} {
		before := len(store.profiles)
		w := request("GET", "/alpha?period="+period+"&tz=UTC", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, before+1, len(store.profiles), "one shared Stats read per Home")
		matches := markers.FindAllStringSubmatch(w.Body.String(), -1)
		require.Len(t, matches, 2)
		require.Equal(t, "plays.1000", matches[0][1])
		require.Equal(t, "days.30", matches[1][1])
		require.Contains(t, html.UnescapeString(w.Body.String()), "+5 groups")
		require.Contains(t, w.Body.String(), `/alpha/milestones?tz=UTC`)
	}
	store.feedbackReads = 0
	for _, lang := range []string{"en", "pt-BR"} {
		w := request("GET", "/alpha/milestones?period=day&tz=America%2FSao_Paulo", lang)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Len(t, markers.FindAllString(w.Body.String(), -1), 35)
		require.Equal(t, 13, strings.Count(w.Body.String(), `class="milestone-level is-reached"`))
		require.Contains(t, w.Body.String(), "America/Sao_Paulo")
		require.Contains(t, w.Body.String(), `data-earned="track:1:gold"`)
		require.Contains(t, w.Body.String(), "Fictional song &lt;test&gt;")
		require.Contains(t, w.Body.String(), `/alpha/track/1?tz=America%2fSao_Paulo`)
		require.Contains(t, w.Body.String(), `<time datetime=`)
		// Every reached level card carries its stored earn date after the state label.
		require.Equal(t, 13, strings.Count(w.Body.String(), `· <time datetime=`))
		require.NotContains(t, w.Body.String(), "ZgotmplZ")
		if lang == "pt-BR" {
			require.Contains(t, w.Body.String(), "Começo da trilha")
			require.Contains(t, w.Body.String(), "Ritmo próprio")
		} else {
			require.Contains(t, w.Body.String(), "Starting the trail")
		}
	}
	require.Zero(t, store.feedbackReads)
	w := request("GET", "/beta/milestones?tz=UTC", "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "No awards earned")
	require.NotContains(t, w.Body.String(), `class="milestone-level is-reached"`)
	require.NoError(t, s.SetProfileHomeHidden(t.Context(), 1, "milestones"))
	w = request("GET", "/alpha?tz=UTC", "")
	require.NotContains(t, w.Body.String(), `class="home-milestones"`)
	w = request("GET", "/alpha/milestones?tz=UTC", "")
	require.Len(t, markers.FindAllString(w.Body.String(), -1), 35)
	beforeAwards := store.awardReads
	store.failed = true
	w = request("GET", "/alpha/milestones?tz=UTC", "")
	require.Equal(t, 503, w.Code)
	require.Contains(t, w.Body.String(), "achievements are unavailable")
	require.Empty(t, markers.FindAllString(w.Body.String(), -1))
	require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	require.NoError(t, s.SetProfileHomeHidden(t.Context(), 1, ""))
	w = request("GET", "/alpha?tz=UTC", "")
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), `class="home-milestones"`)
	require.Contains(t, w.Body.String(), "achievements are unavailable")
	require.Equal(t, beforeAwards, store.awardReads)
	store.failed = false
	store.awardFailure = true
	require.Equal(t, 503, request("GET", "/alpha/milestones?tz=UTC", "").Code)
	w = request("GET", "/alpha?tz=UTC", "")
	require.NotContains(t, w.Body.String(), `class="home-milestones"`)
	require.Contains(t, w.Body.String(), "achievements are unavailable")
	store.awardFailure = false
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	for _, path := range []string{"/alpha", "/alpha/milestones", "/alpha/milestones?partial=1"} {
		before := len(store.profiles)
		w = request("GET", path, "")
		require.Equal(t, 404, w.Code)
		require.Equal(t, before, len(store.profiles))
		require.NotContains(t, w.Body.String(), "plays.1000")
		require.NotContains(t, w.Body.String(), "A &lt;script&gt;")
	}
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=0 WHERE id=1`))
	require.True(t, IsPage("/alpha/milestones"))
	require.False(t, IsPage("/alpha/milestones/extra"))
	require.Equal(t, 405, request("POST", "/alpha/milestones", "").Code)
	require.Equal(t, 200, request("HEAD", "/alpha/milestones", "").Code)
	require.Equal(t, 400, request("GET", "/alpha/milestones?period=invalid", "").Code)
	require.Equal(t, "/alpha/milestones?tz=UTC", httpx.SafeReturn("/alpha/milestones?tz=UTC"))
	require.Equal(t, "/beta/milestones?tz=UTC", switchURL("beta", "/alpha/milestones", map[string][]string{"tz": {"UTC"}}))
}

// TestMilestoneHistoryMutations303 proves that earned awards survive history deletion.
func TestMilestoneHistoryMutations303(t *testing.T) {
	s := pageStore(t)
	h, err := NewHandler(s, Options{Sessions: s, Now: func() time.Time { return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) }})
	require.NoError(t, err)
	for i := range 110 {
		require.NoError(t, s.Exec(fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,%d,'milestone-import-%d')`, 1717113600+i*60, i)))
	}
	w := pageRequest(h, "/alpha?period=day&tz=UTC")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `data-milestone="plays.100"`)
	require.NotContains(t, pageRequest(h, "/beta?tz=UTC").Body.String(), `class="home-milestones"`)
	require.NoError(t, s.Exec(`DELETE FROM listens WHERE event_id LIKE 'milestone-import-%'`))
	w = pageRequest(h, "/alpha?tz=UTC")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `data-milestone="plays.100"`)
	// The same private profile is available only after the ordinary session policy authorizes it.
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	require.NoError(t, s.Exec(`UPDATE users SET password=x'01', status='active' WHERE id=1`))
	session, err := s.SaveSession(t.Context(), 1, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	r := httptest.NewRequest("GET", "/alpha/milestones?tz=UTC", nil)
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session.ID.String()})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `data-milestone="plays.100"`)
}

// TestHomeAwardSlots303 verifies zero, one, two and collapsed-many native-link renderings.
func TestHomeAwardSlots303(t *testing.T) {
	s := pageStore(t)
	store := &milestoneStore303{Sqlite: s}
	h, err := NewHandler(store, Options{Now: func() time.Time { return time.Unix(1800000000, 0) }})
	require.NoError(t, err)
	for _, tc := range []struct {
		facts db.HistoricalStats
		n     int
		extra bool
	}{
		{db.HistoricalStats{}, 0, false},
		{db.HistoricalStats{ListenCount: 100}, 1, false},
		{db.HistoricalStats{ListenCount: 100, DaysActive: 7}, 2, false},
		{db.HistoricalStats{ListenCount: 100, DaysActive: 7, LongestStreak: 7}, 2, true},
	} {
		store.facts = tc.facts
		w := pageRequest(h, "/alpha?tz=UTC")
		require.Equal(t, 200, w.Code)
		require.Equal(t, tc.n, strings.Count(w.Body.String(), `data-milestone=`))
		require.Equal(t, tc.n > 0, strings.Contains(w.Body.String(), `class="home-milestones"`))
		if tc.extra {
			require.Contains(t, html.UnescapeString(w.Body.String()), "+1 group")
		}
	}
}
