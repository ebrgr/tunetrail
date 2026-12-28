package webui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestFingerprintMeasures262 covers hand-calculated samples, missing credits, clipping and civil days across DST.
func TestFingerprintMeasures262(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, loc)
	tf := db.Timeframe{From: time.Date(2026, 3, 1, 0, 0, 0, 0, loc), To: time.Date(2026, 3, 31, 23, 59, 59, 0, loc), Resolved: true, Timezone: loc}
	for _, tc := range []struct {
		name                        string
		a                           db.ListeningFingerprint
		active, newArtists, artists int
		want                        [5]float64
	}{
		{"one", db.ListeningFingerprint{Plays: 1, Recordings: 1, RecordingSquares: 1, ArtistCredits: 1, TopArtistCredits: 1}, 1, 1, 1, [5]float64{100.0 / 31, 100, 0, 0, 100}},
		{"same", db.ListeningFingerprint{Plays: 2, Recordings: 1, RecordingSquares: 4, ArtistCredits: 2, TopArtistCredits: 2}, 1, 0, 1, [5]float64{100.0 / 31, 0, 50, 0, 100}},
		{"different", db.ListeningFingerprint{Plays: 2, Recordings: 2, RecordingSquares: 2, ArtistCredits: 2, TopArtistCredits: 1}, 2, 1, 2, [5]float64{200.0 / 31, 50, 0, 50, 50}},
		{"skew", db.ListeningFingerprint{Plays: 10, Recordings: 3, RecordingSquares: 66, ArtistCredits: 10, TopArtistCredits: 8}, 3, 2, 4, [5]float64{300.0 / 31, 50, 70, 34, 80}},
		{"balanced", db.ListeningFingerprint{Plays: 10, Recordings: 3, RecordingSquares: 34, ArtistCredits: 10, TopArtistCredits: 4}, 3, 2, 4, [5]float64{300.0 / 31, 50, 70, 66, 40}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.a.ActiveDates = fingerprintDates(tf.From, tc.active)
			tc.a.NewArtists, tc.a.Artists = tc.newArtists, tc.artists
			got := buildListeningFingerprint(tc.a, tf, now)
			if !got.Complete || len(got.Measures) != 5 || strings.Contains(got.Points, "NaN") {
				t.Fatalf("invalid radar: %+v", got)
			}
			for i, m := range got.Measures {
				if math.Abs(float64(m.Value)-tc.want[i]) > .0001 {
					t.Errorf("%s=%v want %v", m.Key, m.Value, tc.want[i])
				}
			}
		})
	}
	if buildListeningFingerprint(db.ListeningFingerprint{}, tf, now) != nil {
		t.Fatal("empty radar")
	}
	a := db.ListeningFingerprint{Plays: 1, Recordings: 1, RecordingSquares: 1, ActiveDates: fingerprintDates(tf.From, 1)}
	missing := buildListeningFingerprint(a, tf, now)
	if missing.Complete || missing.Measures[1].Available || missing.Measures[4].Available || !missing.Measures[3].Available {
		t.Fatal("missing credits became zeros")
	}
	a.ActiveDates = fingerprintDates(tf.From, 4)
	tf.To = time.Date(2026, 3, 8, 12, 0, 0, 0, loc)
	if got := buildListeningFingerprint(a, tf, now).Measures[0].Value; got != 50 {
		t.Fatalf("partial DST: %v", got)
	}
	a.ActiveDates = []time.Time{db.CivilDayKey(time.Unix(db.DatedListenStart, 0).UTC())}
	tf = db.Timeframe{From: time.Unix(db.DatedListenStart-86400, 0), To: time.Unix(db.DatedListenStart+86400-1, 0), Resolved: true, Timezone: time.UTC}
	if got := buildListeningFingerprint(a, tf, now); got != nil {
		t.Fatal("single dated day should be hidden")
	}
	a.FirstDated = db.DatedListenStart
	tf = db.Timeframe{Period: db.PeriodAllTime, To: time.Unix(db.DatedListenStart+86400*3-1, 0), Resolved: true, Timezone: time.UTC}
	if got := buildListeningFingerprint(a, tf, now).Measures[0].Value; math.Abs(float64(got)-100.0/3) > .0001 {
		t.Fatalf("all-time days: %v", got)
	}
}

type fingerprintReadSpy struct {
	ReadStore
	calls int
}

// GetListeningFingerprint counts aggregate reads; Rewind must make none (ISSUE-375).
func (s *fingerprintReadSpy) GetListeningFingerprint(ctx context.Context, tf db.Timeframe, includeDiscovery bool) (db.ListeningFingerprint, error) {
	s.calls++
	return s.ReadStore.GetListeningFingerprint(ctx, tf, includeDiscovery)
}

// TestFingerprintHTML262 checks both languages and server HTML on Home, visibility before the read, and that Rewind has no section (ISSUE-375).
func TestFingerprintHTML262(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,1768003200),(1,1,1768089600),(1,3,1768176000)`); err != nil {
		t.Fatal(err)
	}
	spy := &fingerprintReadSpy{ReadStore: s}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(spy, Options{Languages: catalog, Now: func() time.Time { return time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		r := httptest.NewRequest("GET", "/alpha?period=all_time", nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
		b := w.Body.String()
		for _, want := range []string{`viewBox="0 0 320 280"`, `class="radar-data"`, `class="fingerprint-values"`, `scope="row"`, `aria-labelledby="radar-title radar-desc"`} {
			if !strings.Contains(b, want) {
				t.Errorf("%s missing %s", lang, want)
			}
		}
		if strings.Contains(b, "ZgotmplZ") || strings.Contains(b, "NaN") {
			t.Fatal("invalid SVG")
		}
		if lang == "pt-BR" && (!strings.Contains(b, "Constância") || !strings.Contains(b, "Concentração") || !strings.Contains(b, "33,3%")) {
			t.Fatal("missing Portuguese values")
		}
	}
	before := spy.calls
	// Rewind renders neither the section nor reads its aggregates.
	if w := pageRequest(h, "/alpha/rewind?year=2026&month=1&tz=UTC"); w.Code != 200 || spy.calls != before || strings.Contains(w.Body.String(), "fingerprint-values") || strings.Contains(w.Body.String(), "radar-data") {
		t.Fatal("Rewind rendered or read the fingerprint")
	}
	if w := pageRequest(h, "/alpha?period=all_time"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if spy.calls != before+3 {
		t.Fatal("Home must reuse its aggregate and read the two other profiles once")
	}
	before = spy.calls
	if err := s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	w := pageRequest(h, "/alpha/rewind?year=2026&month=1&tz=UTC")
	if w.Code != 404 || spy.calls != before || strings.Contains(w.Body.String(), "fingerprint-values") {
		t.Fatal("private fingerprint exposed")
	}
	privateHome := pageRequest(h, "/alpha?period=all_time")
	if privateHome.Code != 404 || spy.calls != before {
		t.Fatal("private Home queried fingerprint")
	}
	empty := pageRequest(h, "/empty/rewind?year=2026&month=1&tz=UTC")
	if empty.Code != 200 || strings.Contains(empty.Body.String(), "fingerprint-values") || spy.calls != before {
		t.Fatal("empty radar rendered or queried")
	}
}

// fingerprintDates creates independent civil-date samples, avoiding elapsed-hour assumptions around DST.
func fingerprintDates(from time.Time, n int) []time.Time {
	dates := make([]time.Time, n)
	for i := range dates {
		dates[i] = db.CivilDayKey(from).AddDate(0, 0, i)
	}
	return dates
}

// TestFingerprintConsistencyWindows262 verifies the exact eligible dates, including partial and future exclusions.
func TestFingerprintConsistencyWindows262(t *testing.T) {
	for _, zone := range []string{"UTC", "America/New_York", "Asia/Kathmandu"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 3, 8, 12, 0, 0, 0, loc)
		for _, period := range []db.Period{db.PeriodWeek, db.PeriodMonth, db.PeriodYear, db.PeriodDay} {
			t.Run(zone+string(period), func(t *testing.T) {
				from := db.StartTimeFromPeriodAt(period, now)
				tf := db.Timeframe{Period: period, From: from, To: now, Resolved: true, Timezone: loc}
				start := db.CivilDayKey(from).AddDate(0, 0, 1)
				end := db.CivilDayKey(now)
				n := int((end.Unix()-start.Unix())/86400) + 1
				// Include the partial start and a future date: neither may increase the numerator.
				a := db.ListeningFingerprint{Plays: int64(n + 1), Recordings: 1, RecordingSquares: float64((n + 1) * (n + 1)), ActiveDates: fingerprintDates(from, n+2)}
				got := buildListeningFingerprint(a, tf, now)
				if period == db.PeriodDay {
					if got != nil {
						t.Fatal("Day must hide the fingerprint")
					}
					return
				}
				if got == nil || got.Measures[0].Value != 100 {
					t.Fatalf("%s: days=%d, got=%+v", period, n, got)
				}
				if period == db.PeriodWeek && n != 7 {
					t.Fatalf("week=%d days", n)
				}
				if period == db.PeriodMonth && n != 28 {
					t.Fatalf("February->March=%d days", n)
				}
				if period == db.PeriodYear && n != 365 {
					t.Fatalf("year=%d days", n)
				}
				if got.Plays != a.Plays {
					t.Fatal("the other metrics lost their original period plays")
				}
				a.ActiveDates = []time.Time{db.CivilDayKey(from)}
				if got := buildListeningFingerprint(a, tf, now).Measures[0].Value; got != 0 {
					t.Fatalf("partial start counted: %v", got)
				}
			})
		}
		// Calendar ranges retain their start but stop today, even if their end is still in the future.
		for _, tf := range []db.Timeframe{
			{Year: 2026, Month: 3, Timezone: loc}, {Year: 2026, Timezone: loc}, {Year: 2026, Week: 10, Timezone: loc},
			{From: time.Date(2026, 3, 1, 15, 0, 0, 0, loc), To: time.Date(2026, 3, 31, 20, 0, 0, 0, loc), Timezone: loc},
		} {
			from, _ := db.TimeframeToTimeRangeAt(tf, now)
			n := int((db.CivilDayKey(now).Unix()-db.CivilDayKey(from).Unix())/86400) + 1
			a := db.ListeningFingerprint{Plays: int64(n + 3), Recordings: 1, RecordingSquares: 1, ActiveDates: fingerprintDates(from, n+3)}
			got := buildListeningFingerprint(a, tf, now)
			if got == nil || got.Measures[0].Value != 100 {
				t.Fatalf("calendar %s %+v: %+v", zone, tf, got)
			}
			a.ActiveDates = []time.Time{db.CivilDayKey(now).AddDate(0, 0, 1)}
			if got := buildListeningFingerprint(a, tf, now).Measures[0].Value; got != 0 {
				t.Fatalf("future date counted: %v", got)
			}
		}
	}
	// A leap-year rolling interval uses the actual civil-date difference, not a hardcoded 365.
	now := time.Date(2024, 3, 8, 12, 0, 0, 0, time.UTC)
	from := now.AddDate(-1, 0, 0)
	tf := db.Timeframe{Period: db.PeriodYear, From: from, To: now, Resolved: true, Timezone: time.UTC}
	a := db.ListeningFingerprint{Plays: 1, Recordings: 1, RecordingSquares: 1, ActiveDates: []time.Time{db.CivilDayKey(now)}}
	if got := buildListeningFingerprint(a, tf, now).Measures[0].Value; math.Abs(float64(got)-100.0/366) > .00001 {
		t.Fatalf("leap year: %v", got)
	}
}

// TestHomeFingerprintWeekAndDay262 exercises the real SQLite dates and keeps clock data on hidden periods.
func TestHomeFingerprintWeekAndDay262(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`DELETE FROM listens`); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 8, 12, 0, 0, 0, loc)
	for i := 0; i <= 7; i++ {
		at := now.AddDate(0, 0, -i).Unix()
		if err := s.Exec(fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,%d)`, at)); err != nil {
			t.Fatal(err)
		}
	}
	h, err := NewHandler(s, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	b := pageRequest(h, "/alpha?period=week&tz=America/New_York")
	if b.Code != 200 || !strings.Contains(b.Body.String(), "100.0%") || !strings.Contains(b.Body.String(), "8 plays") {
		t.Fatal("week lost its original plays or seven-day consistency")
	}
	b = pageRequest(h, "/alpha?period=day&tz=America/New_York")
	if b.Code != 200 || !strings.Contains(b.Body.String(), "fingerprint-title") || !strings.Contains(b.Body.String(), "listening-hours-card") || !strings.Contains(b.Body.String(), "has-fingerprint") {
		t.Fatal("Day must show its Home radar beside the hours")
	}
}
