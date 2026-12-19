package sqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

func (s *Sqlite) CountListens(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(timeframe)
	var count int64
	err := s.queryRowContext(ctx,
		`SELECT COUNT(*) FROM listens WHERE listened_at BETWEEN ? AND ?`,
		t1.Unix(), t2.Unix()).Scan(&count)
	return count, err
}

func (s *Sqlite) CountListensToItem(ctx context.Context, opts db.TimeListenedOpts) (int64, error) {
	// Linked occurrence credits contribute once alongside legacy track relations.
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(opts.Timeframe)
	var count int64
	var err error
	switch {
	case opts.ArtistID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COUNT(*) FROM listens l
			JOIN `+occurrenceArtistRelations+` at2 ON l.track_id = at2.track_id
			WHERE l.listened_at BETWEEN ? AND ? AND at2.artist_id = ?`,
			t1.Unix(), t2.Unix(), opts.ArtistID).Scan(&count)
	case opts.AlbumID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COUNT(*) FROM listens l
			JOIN tracks t ON l.track_id = t.id
			WHERE l.listened_at BETWEEN ? AND ? AND t.release_id = ?`,
			t1.Unix(), t2.Unix(), opts.AlbumID).Scan(&count)
	case opts.TrackID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COUNT(*) FROM listens
			WHERE listened_at BETWEEN ? AND ? AND track_id = ?`,
			t1.Unix(), t2.Unix(), opts.TrackID).Scan(&count)
	default:
		return 0, errors.New("CountListensToItem: an id must be provided")
	}
	if err != nil {
		return 0, fmt.Errorf("CountListensToItem: %w", err)
	}
	return count, nil
}

// CountTimeListened preserves total listening time, including undated events in all-time reads.
func (s *Sqlite) CountTimeListened(ctx context.Context, timeframe db.Timeframe) (int64, error) {
	// Period reads retain the original single aggregate; the historical panel requests dated time separately.
	t1, t2 := db.StatisticsTimeRange(timeframe)
	var seconds int64
	err := s.queryRowContext(ctx, `
        SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
        FROM listens l LEFT JOIN tracks t ON l.track_id = t.id
        WHERE l.listened_at BETWEEN ? AND ?`, t1.Unix(), t2.Unix()).Scan(&seconds)
	return seconds, err
}

// CountTimeStatistics computes dated time in the existing duration scan for daily averages.
func (s *Sqlite) CountTimeStatistics(ctx context.Context, timeframe db.Timeframe) ([2]int64, error) {
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(timeframe)
	var seconds [2]int64
	err := s.queryRowContext(ctx, `
		SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0),
			COALESCE(SUM(CASE WHEN l.listened_at >= ? THEN COALESCE(l.duration_played, t.duration) ELSE 0 END), 0)
		FROM listens l LEFT JOIN tracks t ON l.track_id = t.id
		WHERE l.listened_at BETWEEN ? AND ?`,
		db.DatedListenStart, t1.Unix(), t2.Unix()).Scan(&seconds[0], &seconds[1])
	return seconds, err
}

func (s *Sqlite) CountTimeListenedToItem(ctx context.Context, opts db.TimeListenedOpts) (int64, error) {
	// Linked occurrence credits contribute once alongside legacy track relations.
	// Calendar aggregates exclude undated events; all-time totals retain them.
	t1, t2 := db.StatisticsTimeRange(opts.Timeframe)
	// Keep catalog fallback and playback measurements within the same period.
	var seconds int64
	var err error
	switch {
	case opts.ArtistID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
			FROM listens l LEFT JOIN tracks t ON l.track_id = t.id
			JOIN `+occurrenceArtistRelations+` at2 ON l.track_id = at2.track_id
			WHERE l.listened_at BETWEEN ? AND ? AND at2.artist_id = ?`,
			t1.Unix(), t2.Unix(), opts.ArtistID).Scan(&seconds)
	case opts.AlbumID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
			FROM listens l JOIN tracks t ON l.track_id = t.id
			WHERE l.listened_at BETWEEN ? AND ? AND t.release_id = ?`,
			t1.Unix(), t2.Unix(), opts.AlbumID).Scan(&seconds)
	case opts.TrackID > 0:
		err = s.queryRowContext(ctx, `
			SELECT COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
			FROM listens l LEFT JOIN tracks t ON l.track_id = t.id
			WHERE l.listened_at BETWEEN ? AND ? AND l.track_id = ?`,
			t1.Unix(), t2.Unix(), opts.TrackID).Scan(&seconds)
	default:
		return 0, errors.New("CountTimeListenedToItem: an id must be provided")
	}
	if err != nil {
		return 0, fmt.Errorf("CountTimeListenedToItem: %w", err)
	}
	return seconds, nil
}
