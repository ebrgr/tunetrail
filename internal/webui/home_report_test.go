package webui

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

// TestHomePeriodNightAndWeeks315 uses real SQL to cover the exact local hour boundaries and ISO year edges.
func TestHomePeriodNightAndWeeks315(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec("DELETE FROM listens"); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2025, 12, 28, 0, 0, 0, 0, loc)
	for _, at := range []time.Time{from.Add(5*time.Hour + 59*time.Minute), from.Add(6 * time.Hour), from.Add(17*time.Hour + 59*time.Minute), from.Add(18 * time.Hour), from.AddDate(0, 0, 1), from.AddDate(0, 0, 3), from.AddDate(0, 0, 4)} {
		testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 1, Time: at})
	}
	tf := db.Timeframe{Period: db.PeriodMonth, From: from, To: from.AddDate(0, 0, 6), Resolved: true, Timezone: loc}
	a, err := s.GetListeningFingerprint(db.WithProfile(t.Context(), 1), tf, true)
	if err != nil {
		t.Fatal(err)
	}
	facts := buildHomePeriodFacts(a, db.PeriodMonth)
	if facts.NewArtists != a.NewArtists || facts.Artists != a.Artists || facts.Artists == 0 {
		t.Fatal("first-heard artists missing", facts)
	}
	if facts.Weeks != 2 || facts.Streak != 2 || math.Abs(float64(facts.Night)-500.0/7) > .001 {
		t.Fatalf("facts: %+v", facts)
	}
	for _, period := range []db.Period{db.PeriodDay, db.PeriodWeek, db.PeriodMonth, db.PeriodYear, db.PeriodAllTime} {
		f := buildHomePeriodFacts(a, period)
		if f.ShowArtists != (period != db.PeriodAllTime) || f.ShowStreak != (period != db.PeriodDay && period != db.PeriodAllTime) || f.ShowWeeks != (period == db.PeriodMonth || period == db.PeriodYear || period == db.PeriodAllTime) {
			t.Fatal(period, f)
		}
	}
}

type reportSpy315 struct {
	ReadStore
	now                                 time.Time
	current, previous, discovery, peers int
	fingerprints                        []int32
	aggregates                          map[int32]db.ListeningFingerprint
	failProfile                         int32
}

// GetListenActivity classifies shared period reads independently from the historical activity grid.
func (s *reportSpy315) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	if o.Timeframe != nil && o.Timeframe.Resolved {
		if o.Timeframe.To.Before(s.now.Add(-time.Hour)) {
			s.previous++
		} else {
			s.current++
		}
	}
	return s.ReadStore.GetListenActivity(ctx, o)
}

// GetListeningFingerprint records scope and discovery demand, with optional deterministic peer failures.
func (s *reportSpy315) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, discovery bool) (db.ListeningFingerprint, error) {
	id := db.ProfileID(ctx)
	s.fingerprints = append(s.fingerprints, id)
	if discovery {
		s.discovery++
	}
	if s.failProfile == id {
		return db.ListeningFingerprint{}, errors.New("synthetic peer failure")
	}
	if s.aggregates != nil {
		return s.aggregates[id], nil
	}
	return s.ReadStore.GetListeningFingerprint(ctx, tf, discovery)
}

// ListListeningProfiles observes the radar's exclusive global read in direct loader tests.
func (s *reportSpy315) ListListeningProfiles(ctx context.Context) ([]models.ListeningProfile, error) {
	s.peers++
	return s.ReadStore.ListListeningProfiles(ctx)
}

// TestHomeAverageByProfile315 proves unweighted means, unavailable credits, one-profile equality and fail-closed reference.
func TestHomeAverageByProfile315(t *testing.T) {
	s := pageStore(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	tf := db.Timeframe{Period: db.PeriodWeek, From: now.AddDate(0, 0, -7), To: now, Resolved: true, Timezone: time.UTC}
	a := db.ListeningFingerprint{Plays: 100, Recordings: 1, RecordingSquares: 10000, Artists: 1, NewArtists: 1, ArtistCredits: 100, TopArtistCredits: 100, ActiveDates: []time.Time{db.CivilDayKey(now)}}
	b := db.ListeningFingerprint{Plays: 2, Recordings: 2, RecordingSquares: 2, ActiveDates: []time.Time{db.CivilDayKey(now)}}
	spy := &reportSpy315{ReadStore: s, aggregates: map[int32]db.ListeningFingerprint{1: a, 2: b}}
	h, err := NewHandler(spy, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Exec("UPDATE listening_profiles SET require_login=1,home_hidden='fingerprint' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	radar, err := h.readHomeRadar(db.WithProfile(t.Context(), 1), 1, a, tf, now)
	if err != nil || radar.Reference == nil || !radar.Reference.Complete || radar.Reference.Measures[1].Value != 100 || radar.Reference.Measures[2].Value != 49.5 {
		t.Fatalf("unweighted/missing-credit mean: %+v %v", radar.Reference, err)
	}
	if len(spy.fingerprints) != 2 || spy.fingerprints[0] != 2 || spy.fingerprints[1] != 3 {
		t.Fatal("personal aggregate reread", spy.fingerprints)
	}
	spy.failProfile = 2
	radar, err = h.readHomeRadar(t.Context(), 1, a, tf, now)
	if err == nil || radar.Reference != nil || radar.Personal == nil {
		t.Fatal("partial population published")
	}
	spy.failProfile = 0
	if err := s.Exec("DELETE FROM listening_profiles WHERE id IN(2,3)"); err != nil {
		t.Fatal(err)
	}
	radar, err = h.readHomeRadar(t.Context(), 1, a, tf, now)
	if err != nil || radar.Reference.Points != radar.Personal.Points {
		t.Fatal("one-profile coordinates differ", err)
	}
	// Equal polygons must paint the personal stroke last, above the dotted mean.
	var html bytes.Buffer
	if err := h.templates.ExecuteTemplate(&html, "partial/home-fingerprint", radar.Personal); err != nil {
		t.Fatal(err)
	}
	mean, personal := strings.Index(html.String(), `class="radar-reference"`), strings.Index(html.String(), `class="radar-data"`)
	if mean < 0 || personal <= mean {
		t.Fatal("reference paints over the coincident personal line")
	}
	day := tf
	day.Period = db.PeriodDay
	day.From = now.AddDate(0, 0, -1)
	if deriveListeningFingerprint(a, day, now, true) == nil || buildListeningFingerprint(a, day, now) != nil {
		t.Fatal("Home day changed Rewind contract")
	}
}

// TestHomeVisibilityReads315 checks combinations before IO, including all new sections hidden.
func TestHomeVisibilityReads315(t *testing.T) {
	s := pageStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name, shown                                    string
		current, previous, peers, aggregate, discovery int
	}{
		{"none", "", 0, 0, 0, 0, 0},
		{"shared", "quick_facts,metadata,period_comparison", 1, 1, 0, 0, 0},
		{"clock", "hours", 0, 0, 0, 1, 0},
		{"facts", "period_facts", 0, 0, 0, 1, 1},
		{"clock and facts", "hours,period_facts", 0, 0, 0, 1, 1},
		{"radar", "fingerprint", 0, 0, 1, 3, 3},
		{"radar and facts", "fingerprint,period_facts", 0, 0, 1, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &reportSpy315{ReadStore: s, now: now}
			h, err := NewHandler(spy, Options{Now: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			var hidden []string
			for _, key := range models.HomeSections {
				if !strings.Contains(","+tc.shown+",", ","+key+",") {
					hidden = append(hidden, key)
				}
			}
			p := &LivePage{Page: Page{Profile: &Profile{ID: 1, Slug: "alpha"}, Period: "week"}, homeHidden: strings.Join(hidden, ","), Errors: map[string]bool{}, Options: db.GetItemsOpts{Timeframe: db.Timeframe{Timezone: time.UTC}}}
			h.loadHome(db.WithProfile(t.Context(), 1), p)
			if spy.current != tc.current || spy.previous != tc.previous || spy.peers != tc.peers || len(spy.fingerprints) != tc.aggregate || spy.discovery != tc.discovery {
				t.Fatalf("reads: current=%d prev=%d peers=%d fingerprints=%v discovery=%d", spy.current, spy.previous, spy.peers, spy.fingerprints, spy.discovery)
			}
		})
	}
}

// TestHomeReportHTML315 verifies the approved matrix, order, localization and absent peer identity in server HTML.
func TestHomeReportHTML315(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		for _, period := range []string{"day", "week", "month", "year", "all_time"} {
			r := httptest.NewRequest("GET", "/alpha?period="+period+"&tz=UTC", nil)
			r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(body, "ZgotmplZ") || strings.Contains(body, "NaN") {
				t.Fatal(period, w.Code)
			}
			// Preserve the original cover cards and track list, changing only their place before the KPIs.
			if strings.Contains(body, "home-rankings") || strings.Contains(body, "ranking-leader") || strings.Count(body, `class="feature-section"`) != 2 || !strings.Contains(body, `class="hero"`) {
				t.Fatal("Home replaced its original cover cards or track list")
			}
			positions := []string{`class="activity"`, `class="stats home-totals"`, `class="feature-section"`, `class="tracks"`, `class="home-kpis"`, `class="home-listening-pattern`}
			previous := -1
			for _, marker := range positions {
				at := strings.Index(body, marker)
				if at <= previous {
					t.Fatalf("%s order %s", period, marker)
				}
				previous = at
			}
			start := strings.Index(body, `class="home-fingerprint"`)
			end := strings.Index(body[start:], "</section>") + start
			radar := body[start:end]
			if !strings.Contains(radar, `class="fingerprint-values"`) || !strings.Contains(radar, `class="graph-values fingerprint-details"`) || strings.Contains(radar, "Beta") || strings.Contains(radar, "Exclusive Beta") {
				t.Fatal("radar leaks content", radar)
			}
			if lang == "pt-BR" && !strings.Contains(body, "Impressão digital de escuta") {
				t.Fatal("missing Portuguese")
			}
		}
	}
}

type homeRanks315 struct {
	ReadStore
	kinds []string
}

// RankPositions returns a nonempty deterministic baseline to exercise the original Home track comparison.
func (s *homeRanks315) RankPositions(_ context.Context, kind string, _ db.GetItemsOpts, ids []int32) (db.RankPositions, error) {
	s.kinds = append(s.kinds, kind)
	ranks := db.RankPositions{Listened: true, Ranks: map[int32]int64{}}
	for _, id := range ids {
		ranks.Ranks[id] = 2
	}
	return ranks, nil
}

// TestHomeRankAndRewindIsolation315 verifies the track-only batch, comparison gating and unchanged Rewind reads.
func TestHomeRankAndRewindIsolation315(t *testing.T) {
	s := pageStore(t)
	spy := &homeRanks315{ReadStore: s}
	h, err := NewHandler(spy, Options{})
	if err != nil {
		t.Fatal(err)
	}
	pageRequest(h, "/alpha?period=week")
	if strings.Join(spy.kinds, ",") != "tracks" {
		t.Fatal("rank batches", spy.kinds)
	}
	if err := s.SetProfileHomeHidden(t.Context(), 1, "period_comparison"); err != nil {
		t.Fatal(err)
	}
	spy.kinds = nil
	pageRequest(h, "/alpha?period=week")
	pageRequest(h, "/alpha?period=all_time")
	if len(spy.kinds) != 0 {
		t.Fatal("hidden or all-time comparison queried", spy.kinds)
	}
	probe := &reportSpy315{ReadStore: s}
	rewind, err := NewHandler(probe, Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body := pageRequest(rewind, "/alpha/rewind?year="+now.Format("2006")+"&tz=UTC").Body.String()
	// ISSUE-375: Rewind reads no fingerprint aggregate at all.
	if len(probe.fingerprints) != 0 || strings.Contains(body, "radar-reference") || strings.Contains(body, "home-period-facts") {
		t.Fatal("Rewind gained report reads or presentation", probe.fingerprints)
	}
}

type homeActivityFailure315 struct{ ReadStore }

// GetListenActivity fails only the period read, leaving historical activity usable.
func (s homeActivityFailure315) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	if o.Timeframe != nil && o.Timeframe.Resolved {
		return nil, errors.New("synthetic activity failure")
	}
	return s.ReadStore.GetListenActivity(ctx, o)
}

// TestHomeReportFailure315 keeps shared consumers unavailable instead of inventing a zero period total.
func TestHomeReportFailure315(t *testing.T) {
	s := pageStore(t)
	h, err := NewHandler(homeActivityFailure315{ReadStore: s}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"", "quick_facts"} {
		if err := s.SetProfileHomeHidden(t.Context(), 1, hidden); err != nil {
			t.Fatal(err)
		}
		w := pageRequest(h, "/alpha?period=week")
		b := w.Body.String()
		if w.Code != 200 || !strings.Contains(b, "Metadata unavailable") || strings.Contains(b, `class="home-period-count"`) {
			t.Fatalf("shared failure: %d %s", w.Code, b)
		}
	}
}

// TestHomeFingerprintOriginalBlock315 keeps the original note and two-column definitions, with only reference/legend added.
func TestHomeFingerprintOriginalBlock315(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, requestWithLanguage("/alpha?period=all_time&tz=UTC", lang))
		body := w.Body.String()
		start := strings.Index(body, `<section class="home-fingerprint"`)
		if w.Code != 200 || start < 0 {
			t.Fatal("missing fingerprint", lang, w.Code)
		}
		end := strings.Index(body[start:], "</section>") + start
		block := body[start:end]
		view := catalog.Resolve(requestWithLanguage("/", lang))
		for _, key := range []string{"fingerprint.title", "fingerprint.note", "fingerprint.details", "fingerprint.scale", "fingerprint.consistency_help"} {
			if !strings.Contains(block, view.T(key)) {
				t.Fatal("original fingerprint copy missing", lang, key)
			}
		}
		if strings.Count(block, `scope="col"`) != 2 || strings.Count(block, `scope="row"`) != 5 || strings.Count(block, `class="home-radar-legend"`) != 1 || !strings.Contains(block, `class="radar-reference"`) {
			t.Fatal("extra columns or missing overlay", lang, block)
		}
		if strings.Contains(block, `home-radar-desc`) || strings.Contains(block, "Your listening style") {
			t.Fatal("custom replacement presentation remained")
		}
	}
}

// TestHomeShortChartTooltips315 keeps the existing short tooltip accessible on every rendered axis and client segment.
func TestHomeShortChartTooltips315(t *testing.T) {
	s := pageStore(t)
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha?period=all_time&tz=UTC").Body.String()
	if strings.Count(body, `class="chart-tip fingerprint-tip`) != 5 || !strings.Contains(body, `class="chart-tip software-tip" tabindex="0" role="img"`) {
		t.Fatal("chart targets missing keyboard access")
	}
	if !strings.Contains(strings.ToLower(body), `data-tip="consistency ·`) || !strings.Contains(body, `data-tip="Not informed ·`) || strings.Contains(body, `style="flex-grow:ZgotmplZ`) {
		t.Fatal("tooltip label or segment width invalid")
	}
}

// TestHomeFirstHeardArtistFact315 restores the original translated fact outside All, without restoring removed series.
func TestHomeFirstHeardArtistFact315(t *testing.T) {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		for _, period := range []string{"day", "week", "month", "year", "all_time"} {
			req := requestWithLanguage("/alpha?period="+period+"&tz=UTC", lang)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			body := w.Body.String()
			view := catalog.Resolve(req)
			if w.Code != 200 || strings.Contains(body, view.T("home.new_artists")) != (period != "all_time") {
				t.Fatal("first-heard fact visibility/translation", lang, period, w.Code)
			}
			if period != "all_time" && !strings.Contains(body, "<dd>1 / 1</dd>") {
				t.Fatal("first-heard artist count missing", lang, period)
			}
			if strings.Contains(body, "home-evolution") || strings.Contains(body, "home-series") {
				t.Fatal("removed activity series returned")
			}
		}
	}
}
