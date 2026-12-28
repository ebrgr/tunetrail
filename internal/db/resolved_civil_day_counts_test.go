package db

import (
	"errors"
	"testing"
	"time"
)

// TestResolveDayCountCalendarPin pins completed, running and future calendar
// periods against one clock (ISSUE-176).
func TestResolveDayCountCalendarPin(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		tf       Timeframe
		days     int64
		from, to string // UTC instants, "now" means the captured clock
	}{
		{Timeframe{Year: 2026, Month: 10, Timezone: time.UTC}, 31, "2026-10-01T00:00:00Z", "2026-10-31T23:59:59Z"},
		{Timeframe{Year: 2026, Month: 11, Timezone: time.UTC}, 5, "2026-11-01T00:00:00Z", "now"},
		{Timeframe{Year: 2026, Month: 12, Timezone: time.UTC}, 31, "2026-12-01T00:00:00Z", "2026-12-31T23:59:59Z"},
		{Timeframe{Year: 2026, Timezone: time.UTC}, 309, "2026-01-01T00:00:00Z", "now"},
		{Timeframe{Year: 2025, Timezone: time.UTC}, 365, "2025-01-01T00:00:00Z", "2025-12-31T23:59:59Z"},
		{Timeframe{Year: 2024, Timezone: time.UTC}, 366, "2024-01-01T00:00:00Z", "2024-12-31T23:59:59Z"},
		{Timeframe{Year: 2026, Week: 45, Timezone: time.UTC}, 4, "2026-11-02T00:00:00Z", "now"},
		{Timeframe{Year: 2026, Week: 44, Timezone: time.UTC}, 7, "2026-10-26T00:00:00Z", "2026-11-01T23:59:59Z"},
		// DST: the running month starts on the first real instant of Nov 1 EST.
		{Timeframe{Year: 2026, Month: 11, Timezone: newYork}, 5, "2026-11-01T04:00:00Z", "now"},
	}
	for _, tc := range cases {
		tf, days, err := ResolveDayCount(tc.tf, now, 0, false)
		if err != nil || days != tc.days || !tf.Resolved {
			t.Fatalf("%+v: days=%d err=%v", tc, days, err)
		}
		wantFrom, _ := time.Parse(time.RFC3339, tc.from)
		if !tf.From.Equal(wantFrom) {
			t.Fatalf("%+v: From=%v want %v", tc, tf.From, wantFrom)
		}
		if tc.to == "now" {
			if !tf.To.Equal(now) {
				t.Fatalf("%+v: To=%v want the captured clock %v", tc, tf.To, now)
			}
		} else {
			wantTo, _ := time.Parse(time.RFC3339, tc.to)
			if !tf.To.Equal(wantTo) {
				t.Fatalf("%+v: To=%v want %v", tc, tf.To, wantTo)
			}
		}
	}
}

// TestResolveDayCountRollingAndAllTime keeps rolling windows distinct from
// calendars and all-time anchored on the first listen.
func TestResolveDayCountRollingAndAllTime(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tf    Timeframe
		first int64
		has   bool
		days  int64
	}{{Timeframe{Period: PeriodWeek, Timezone: time.UTC}, 0, false, 7},
		{Timeframe{Period: PeriodDay, Timezone: time.UTC}, 0, false, 1},
		{Timeframe{From: now.Add(-48 * time.Hour), To: now, Timezone: time.UTC}, 0, false, 2},
		{Timeframe{From: now.Add(-time.Hour), To: now, Timezone: time.UTC}, 0, false, 1},
		{Timeframe{Period: PeriodAllTime, Timezone: time.UTC}, 0, false, 1},
		{Timeframe{Period: PeriodAllTime, Timezone: time.UTC}, now.AddDate(0, 0, -4).Unix(), true, 5},
		{Timeframe{Period: PeriodAllTime, Timezone: time.UTC}, now.AddDate(0, 0, 1).Unix(), true, 1},
	} {
		tf, days, err := ResolveDayCount(tc.tf, now, tc.first, tc.has)
		if err != nil || days != tc.days {
			t.Fatalf("%+v: days=%d err=%v", tc, days, err)
		}
		if !tf.Resolved {
			t.Fatalf("%+v: not resolved", tc)
		}
	}
	allTime, _, err := ResolveDayCount(Timeframe{Period: PeriodAllTime, Timezone: time.UTC}, now, 0, false)
	if err != nil || !allTime.From.IsZero() || !allTime.To.Equal(now) {
		t.Fatalf("all-time bounds: %+v %v", allTime, err)
	}
	if _, _, err := ResolveDayCount(Timeframe{Resolved: true, From: now}, now, 0, false); err == nil {
		t.Fatal("already resolved timeframe accepted")
	}
	if _, _, err := ResolveDayCount(Timeframe{From: now, To: now.Add(-time.Second)}, now, 0, false); err == nil {
		t.Fatal("inverted interval accepted")
	}
	if _, _, err := ResolveDayCount(Timeframe{}, now, 0, false); !errors.Is(err, nil) {
		t.Fatalf("empty timeframe: %v", err)
	}
}
