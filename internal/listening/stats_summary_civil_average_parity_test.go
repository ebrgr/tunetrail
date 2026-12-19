package listening_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/handlers"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

// issue176Fixture reproduces the ISSUE-176 data: twenty listens per day on the
// first three days of January 2023 and one listen on each of the next 117 civil
// dates, all UTC, for profile 1.
func issue176Fixture(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	if err := cfg.Load(func(string) string { return "" }, "test"); err != nil {
		t.Fatal(err)
	}
	s, err := sqlite.NewInMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	testfixtures.Profile(t, s, 1, "repro", "Repro", 1)
	for _, q := range []string{
		`INSERT INTO artists(id) VALUES(1)`,
		`INSERT INTO artist_aliases VALUES(1,'Repro Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(1,0)`,
		`INSERT INTO release_aliases VALUES(1,'Repro Album','User',1)`,
		`INSERT INTO artist_releases VALUES(1,1,1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180)`,
		`INSERT INTO track_aliases VALUES(1,'Repro Track','User',1)`,
		`INSERT INTO artist_tracks VALUES(1,1,1)`,
	} {
		if err := s.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(at time.Time, event string) {
		if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`, at.Unix(), event); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for d := 0; d < 3; d++ {
		day := time.Date(2023, 1, 1+d, 12, 0, 0, 0, time.UTC)
		for i := 0; i < 20; i++ {
			insert(day.Add(time.Duration(i)*time.Minute), fmt.Sprintf("repro-%d", n))
			n++
		}
	}
	for d := 0; d < 117; d++ {
		insert(time.Date(2023, 2, 1+d, 12, 0, 0, 0, time.UTC), fmt.Sprintf("repro-%d", n))
		n++
	}
	return s
}

// TestStatsAndSummaryUseSameCivilMonthAverage pins the issue's reproduction: for the same
// January 2023 selection, /stats and /summary must agree on the daily average
// over the 31 civil days of the month, with the active-day count scoped to it.
func TestStatsAndSummaryUseSameCivilMonthAverage(t *testing.T) {
	s := issue176Fixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	tf := db.Timeframe{Year: 2023, Month: 1, Timezone: time.UTC}
	stats, err := listening.ReadStats(ctx, s, tf)
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 60 {
		t.Fatalf("listen_count = %d, want 60", stats.ListenCount)
	}
	want := float32(60) / 31
	if math.Abs(float64(stats.AvgDailyPlays-want)) > 1e-4 {
		t.Fatalf("stats avg_daily_plays = %v, want %v", stats.AvgDailyPlays, want)
	}
	if stats.DaysActive != 3 {
		t.Fatalf("stats days_active = %d, want 3 (January only)", stats.DaysActive)
	}
	sum, err := summary.GenerateSummary(ctx, s, 1, tf, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Plays != 60 {
		t.Fatalf("summary plays = %d, want 60", sum.Plays)
	}
	if math.Abs(float64(sum.AvgPlaysPerDay-want)) > 1e-4 {
		t.Fatalf("summary avg_plays_per_day = %v, want %v", sum.AvgPlaysPerDay, want)
	}
	if stats.AvgDailyPlays != sum.AvgPlaysPerDay {
		t.Fatalf("parity: stats %v != summary %v", stats.AvgDailyPlays, sum.AvgPlaysPerDay)
	}
}

// TestEmptyPeriodAndProfileHaveZeroAverages covers zero listens and an empty profile:
// the average stays zero and the denominator never divides by zero.
func TestEmptyPeriodAndProfileHaveZeroAverages(t *testing.T) {
	s := issue176Fixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	// A calendar month with no listens: 0 / 30 = 0 with zero active days.
	stats, err := listening.ReadStats(ctx, s, db.Timeframe{Year: 2023, Month: 6, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 0 || stats.AvgDailyPlays != 0 || stats.DaysActive != 0 {
		t.Fatalf("empty month: %+v", stats)
	}
	sum, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{Year: 2023, Month: 6, Timezone: time.UTC}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Plays != 0 || sum.AvgPlaysPerDay != 0 {
		t.Fatalf("empty month summary: %+v", sum)
	}
	// An empty profile keeps all-time averages at zero (denominator is 1).
	testfixtures.Profile(t, s, 2, "silent", "Silent", 1)
	empty := db.WithProfile(context.Background(), 2)
	stats, err = listening.ReadStats(empty, s, db.Timeframe{Period: db.PeriodAllTime, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 0 || stats.AvgDailyPlays != 0 {
		t.Fatalf("empty profile stats: %+v", stats)
	}
	sum, err = summary.GenerateSummary(empty, s, 2, db.Timeframe{Period: db.PeriodAllTime, Timezone: time.UTC}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Plays != 0 || sum.AvgPlaysPerDay != 0 || sum.AvgMinutesPerDay != 0 {
		t.Fatalf("empty profile summary: %+v", sum)
	}
}

// TestStatsAndSummaryExcludeListensAfterQueryTime checks that a running calendar period is limited to
// the query instant: events after now do not count and today is in the
// denominator, identically in /stats and /summary.
func TestStatsAndSummaryExcludeListensAfterQueryTime(t *testing.T) {
	s := issue176Fixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	now := time.Date(2023, 1, 3, 12, 0, 0, 0, time.UTC)
	// The fixture puts 20 listens per day at 12:00-12:19; a query frozen at
	// 12:00 on Jan 3 counts Jan 1 and 2 in full but only the 12:00 event of
	// Jan 3. The ten added events from 12:01 to 12:10 must all be ignored.
	for i := 1; i <= 10; i++ {
		if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`,
			now.Add(time.Duration(i)*time.Minute).Unix(), fmt.Sprintf("later-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	tf := db.Timeframe{Year: 2023, Month: 1, Timezone: time.UTC}
	stats, err := listening.ReadStatsAt(ctx, s, tf, now)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := summary.GenerateSummary(ctx, s, 1, tf, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 41 {
		t.Fatalf("stats listen_count = %d, want 41 (events after the query instant excluded)", stats.ListenCount)
	}
	if sum.Plays != 41 {
		t.Fatalf("summary plays = %d, want 41", sum.Plays)
	}
	want := float32(41) / 3 // Jan 1-3 inclusive, today counted
	if math.Abs(float64(stats.AvgDailyPlays-want)) > 1e-4 {
		t.Fatalf("stats avg_daily_plays = %v, want %v", stats.AvgDailyPlays, want)
	}
	if math.Abs(float64(sum.AvgPlaysPerDay-want)) > 1e-4 {
		t.Fatalf("summary avg_plays_per_day = %v, want %v", sum.AvgPlaysPerDay, want)
	}
	if stats.AvgDailyPlays != sum.AvgPlaysPerDay {
		t.Fatalf("parity in progress: %v != %v", stats.AvgDailyPlays, sum.AvgPlaysPerDay)
	}
}

// TestStatsAndSummaryUseCivilDatesAcrossDST covers a month that contains a DST transition and
// a fractional-offset zone: the denominator is the civil month length and
// active days are civil dates in the requested zone.
func TestStatsAndSummaryUseCivilDatesAcrossDST(t *testing.T) {
	s := issue176Fixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// March 2026 contains the spring-forward transition on March 8.
	for _, at := range []time.Time{
		time.Date(2026, 3, 7, 23, 59, 59, 0, newYork),
		time.Date(2026, 3, 8, 3, 0, 0, 0, newYork), // after the skipped hour
	} {
		if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`,
			at.Unix(), "dst-"+at.Format("15:04:05")); err != nil {
			t.Fatal(err)
		}
	}
	tf := db.Timeframe{Year: 2026, Month: 3, Timezone: newYork}
	stats, err := listening.ReadStats(ctx, s, tf)
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 2 || stats.DaysActive != 2 {
		t.Fatalf("DST month: %+v", stats)
	}
	if math.Abs(float64(stats.AvgDailyPlays-2.0/31)) > 1e-4 {
		t.Fatalf("DST month avg = %v, want %v", stats.AvgDailyPlays, 2.0/31)
	}
	sum, err := summary.GenerateSummary(ctx, s, 1, tf, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(float64(sum.AvgPlaysPerDay-2.0/31)) > 1e-4 {
		t.Fatalf("DST month summary avg = %v, want %v", sum.AvgPlaysPerDay, 2.0/31)
	}
	kathmandu, err := time.LoadLocation("Asia/Kathmandu")
	if err != nil {
		t.Fatal(err)
	}
	// A listen near local midnight must stay on the same civil date.
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`,
		time.Date(2024, 4, 30, 23, 55, 0, 0, kathmandu).Unix(), "kath-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`,
		time.Date(2024, 5, 1, 0, 5, 0, 0, kathmandu).Unix(), "kath-2"); err != nil {
		t.Fatal(err)
	}
	stats, err = listening.ReadStats(ctx, s, db.Timeframe{Year: 2024, Month: 5, Timezone: kathmandu})
	if err != nil {
		t.Fatal(err)
	}
	if stats.ListenCount != 1 || stats.DaysActive != 1 {
		t.Fatalf("fractional offset civil date: %+v", stats)
	}
}

// TestStatsJSONFieldsAndSummaryAverageStayCompatible proves the public JSON keeps every current
// field with its type, and that /stats and the summary service agree on the average for
// the same calendar recorte.
func TestStatsJSONFieldsAndSummaryAverageStayCompatible(t *testing.T) {
	s := issue176Fixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	call := func(path string) map[string]any {
		req := httptest.NewRequest("GET", path, nil).WithContext(ctx)
		w := httptest.NewRecorder()
		handlers.StatsHandler(s).ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return v
	}
	stats := call("/stats?year=2023&month=1&tz=UTC")
	for _, key := range []string{"listen_count", "track_count", "album_count", "artist_count", "minutes_listened", "days_active", "longest_streak", "avg_daily_plays", "tracks_per_artist", "albums_per_artist"} {
		if _, ok := stats[key].(float64); !ok {
			t.Fatalf("/stats field %s missing or not a JSON number: %#v", key, stats[key])
		}
	}
	if got := stats["listen_count"]; got != float64(60) {
		t.Fatalf("listen_count = %v", got)
	}
	if got := stats["days_active"]; got != float64(3) {
		t.Fatalf("days_active = %v", got)
	}
	// The retained JSON statistics agree with the summary service used by rewind.
	sum, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{Year: 2023, Month: 1, Timezone: time.UTC}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Plays != 60 || sum.AvgMinutesPerDay != 5 || math.Abs(float64(sum.AvgPlaysPerDay)-stats["avg_daily_plays"].(float64)) > 1e-6 {
		t.Fatalf("stats/summary parity: %+v %+v", stats, sum)
	}
}
