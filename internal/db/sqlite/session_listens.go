package sqlite

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// GetSessionListens reads history rows next to a cursor, in the order of the history page
// (ISSUE-095). With newer it returns the rows strictly after the cursor, oldest first;
// otherwise it returns the cursor row and the older ones, newest first. No period filter
// applies, because a session may extend beyond the selected interval.
func (s *Sqlite) GetSessionListens(ctx context.Context, cursor db.SessionListen, newer bool, limit int) ([]db.SessionListen, error) {
	bound, compare, direction := "<=", "<=", "DESC"
	if newer {
		bound, compare, direction = ">=", ">", "ASC"
	}
	order := fmt.Sprintf(" ORDER BY l.listened_at %[1]s, l.track_id %[1]s, l.event_id %[1]s", direction)
	// The plain bound on listened_at lets SQLite seek the index. Durations are joined only
	// after LIMIT, for the rows that are returned.
	rows, err := s.queryContext(ctx, `
		SELECT l.event_id, l.track_id, l.listened_at, l.origin,
		       COALESCE(l.duration_played, t.duration, 0)
		FROM (SELECT * FROM listens l
		      WHERE l.listened_at `+bound+` ? AND (l.listened_at, l.track_id, l.event_id) `+compare+` (?, ?, ?)`+
		order+` LIMIT ?) l
		LEFT JOIN tracks t ON t.id = l.track_id`+order,
		cursor.ListenedAt, cursor.ListenedAt, cursor.TrackID, cursor.EventID, limit)
	if err != nil {
		return nil, fmt.Errorf("GetSessionListens: %w", err)
	}
	defer rows.Close()
	var result []db.SessionListen
	for rows.Next() {
		var r db.SessionListen
		if err := rows.Scan(&r.EventID, &r.TrackID, &r.ListenedAt, &r.Origin, &r.Duration); err != nil {
			return nil, fmt.Errorf("GetSessionListens: scan: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetSessionListens: %w", err)
	}
	return result, nil
}

// GetPeriodSessionListens reads the dated rows whose time falls in [from, to], newest first or
// oldest first, for the sessions view of the history page (ISSUE-368). The duration expression
// is the one of GetSessionListens, so a session spans the same minutes in both views. Event IDs
// are left out: the view groups by time only, and one string less per row matters when the
// interval is the whole history. The read goes through the profile scope like every history read.
func (s *Sqlite) GetPeriodSessionListens(ctx context.Context, from, to int64, oldestFirst bool, limit int) ([]db.SessionListen, error) {
	direction := "DESC"
	if oldestFirst {
		direction = "ASC"
	}
	from = max(from, db.DatedListenStart)
	query := `
		SELECT l.track_id, l.listened_at, l.origin = 'spotify_import', COALESCE(l.duration_played, t.duration, 0)
		FROM listens l LEFT JOIN tracks t ON t.id = l.track_id
		WHERE l.listened_at BETWEEN ? AND ?
		ORDER BY l.listened_at ` + direction + `, l.track_id ` + direction + `, l.event_id ` + direction
	args := []any{from, to}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("GetPeriodSessionListens: %w", err)
	}
	defer rows.Close()
	var result []db.SessionListen
	for rows.Next() {
		var r db.SessionListen
		var spotify bool
		if err := rows.Scan(&r.TrackID, &r.ListenedAt, &spotify, &r.Duration); err != nil {
			return nil, fmt.Errorf("GetPeriodSessionListens: scan: %w", err)
		}
		// Only the Spotify origin changes the span of a listen (sessionSpan); a shared constant
		// avoids one string per row.
		if spotify {
			r.Origin = "spotify_import"
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetPeriodSessionListens: %w", err)
	}
	return result, nil
}
