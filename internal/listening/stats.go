// Package listening composes profile-scoped reads independently of HTTP or HTML.
package listening

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

type Stats struct {
	ListenCount     int64   `json:"listen_count"`
	TrackCount      int64   `json:"track_count"`
	AlbumCount      int64   `json:"album_count"`
	ArtistCount     int64   `json:"artist_count"`
	MinutesListened int64   `json:"minutes_listened"`
	DaysActive      int     `json:"days_active"`
	LongestStreak   int     `json:"longest_streak"`
	AvgDailyPlays   float32 `json:"avg_daily_plays"`
	TracksPerArtist float32 `json:"tracks_per_artist"`
	AlbumsPerArtist float32 `json:"albums_per_artist"`

	// DatedMinutesListened is used for summary averages without changing the stats JSON contract.
	DatedMinutesListened int64 `json:"-"`
}
type StatsStore interface {
	db.ListenStore
	db.TrackStore
	db.AlbumStore
	db.ArtistStore
}

// HistoricalStatsStore answers the all-time panel from one shared read. It stays out of
// StatsStore because it only saves queries: a store without it gives the same numbers
// through ReadStatsUncachedAt (#106).
type HistoricalStatsStore interface {
	ReadHistoricalStats(context.Context, *time.Location, time.Time) (db.HistoricalStats, error)
}

// StatisticsCounter reads the all-time counts in one query. It is optional for the same
// reason; the separate counts of StatsStore are the fallback (#106).
type StatisticsCounter interface {
	CountStatistics(context.Context, db.Timeframe) ([5]int64, error)
}

func Ratio(a, b int64) float32 {
	if b == 0 {
		return 0
	}
	return float32(a) / float32(b)
}

func ReadStats(ctx context.Context, s StatsStore, tf db.Timeframe) (Stats, error) {
	return ReadStatsAt(ctx, s, tf, time.Now())
}

// ReadStatsAt reads statistics for one timeframe against a single captured
// clock. The daily average divides the recorte's reliably dated listens by its civil days
// (ISSUE-176); days_active is scoped to the recorte, while longest_streak keeps
// the historical universe documented before the issue.
func ReadStatsAt(ctx context.Context, s StatsStore, tf db.Timeframe, now time.Time) (Stats, error) {
	// Stores may share the immutable historical panel across HTTP and HTML readers.
	if tf.AllTime() && !tf.Resolved && tf.To.IsZero() && tf.ToUnix == 0 {
		if cached, ok := s.(HistoricalStatsStore); ok {
			facts, err := cached.ReadHistoricalStats(ctx, tf.Timezone, now)
			if err != nil {
				return Stats{}, err
			}
			_, days, err := db.ResolveDayCount(tf, now, facts.FirstUnix, facts.HasFirst)
			if err != nil {
				return Stats{}, err
			}
			v := withRatios(Stats{ListenCount: facts.ListenCount, TrackCount: facts.TrackCount,
				AlbumCount: facts.AlbumCount, ArtistCount: facts.ArtistCount, MinutesListened: facts.SecondsListened / 60,
				DaysActive: facts.DaysActive, LongestStreak: facts.LongestStreak}, days)
			// Daily averages use only reliably dated plays; totals retain every event.
			v.AvgDailyPlays = Ratio(facts.ListenCount-facts.UndatedListenCount, days)
			v.DatedMinutesListened = facts.DatedSecondsListened / 60
			return v, nil
		}
	}
	return ReadStatsUncachedAt(ctx, s, tf, now)
}

// ReadStatsUncachedAt bypasses the composed historical panel cache.
func ReadStatsUncachedAt(ctx context.Context, s StatsStore, tf db.Timeframe, now time.Time) (Stats, error) {
	var v Stats
	var first int64
	hasFirst := false
	if tf.AllTime() {
		var err error
		first, err = s.GetFirstListenUnix(ctx)
		switch {
		case errors.Is(err, db.ErrNotFound):
		case err != nil:
			return v, fmt.Errorf("statistics: first listen: %w", err)
		default:
			hasFirst = true
		}
	}
	resolved, days, err := db.ResolveDayCount(tf, now, first, hasFirst)
	if err != nil {
		return v, fmt.Errorf("statistics: %w", err)
	}
	counts := []struct {
		dst *int64
		get func(context.Context, db.Timeframe) (int64, error)
	}{{&v.ListenCount, s.CountListens}, {&v.TrackCount, s.CountTracks}, {&v.AlbumCount, s.CountAlbums}, {&v.ArtistCount, s.CountArtists}}
	combined, ok := s.(StatisticsCounter)
	var undated int64
	if tf.AllTime() && ok {
		numbers, err := combined.CountStatistics(ctx, resolved)
		if err != nil {
			return v, fmt.Errorf("statistics: %w", err)
		}
		undated = numbers[4]
		for i, c := range counts {
			*c.dst = numbers[i]
		}
	} else {
		for _, c := range counts {
			n, err := c.get(ctx, resolved)
			if err != nil {
				return v, fmt.Errorf("statistics: %w", err)
			}
			*c.dst = n
		}
	}
	seconds, err := s.CountTimeListened(ctx, resolved)
	if err != nil {
		return v, err
	}
	v.MinutesListened = seconds / 60
	v.DatedMinutesListened = v.MinutesListened
	if tf.AllTime() {
		dated := resolved
		dated.From = db.DatedListenFrom(dated.From)
		n, err := s.CountTimeListened(ctx, dated)
		if err != nil {
			return v, err
		}
		v.DatedMinutesListened = n / 60
	}
	v.DaysActive, err = s.GetActiveDays(ctx, resolved)
	if err != nil {
		return v, err
	}
	v.LongestStreak, err = s.GetLongestListenStreak(ctx, db.ListenActivityOpts{Timezone: tf.Timezone, Now: now})
	if err != nil {
		return v, err
	}
	v = withRatios(v, days)
	if tf.AllTime() {
		// The reference reader can lack the combined aggregation optimization.
		if !ok {
			dated := resolved
			dated.From = db.DatedListenFrom(dated.From)
			n, err := s.CountListens(ctx, dated)
			if err != nil {
				return v, err
			}
			undated = v.ListenCount - n
		}
		v.AvgDailyPlays = Ratio(v.ListenCount-undated, days)
	}
	return v, nil
}

// withRatios derives presentation values from the selected facts and civil-day denominator.
func withRatios(v Stats, days int64) Stats {
	v.AvgDailyPlays = Ratio(v.ListenCount, days)
	v.TracksPerArtist = Ratio(v.TrackCount, v.ArtistCount)
	v.AlbumsPerArtist = Ratio(v.AlbumCount, v.ArtistCount)
	return v
}
