package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
)

// readListenDistribution requires a profile and reads its chart intervals in one statement.
func (s *Sqlite) readListenDistribution(ctx context.Context, intervals []db.ListenInterval) ([]db.ListenDistribution, error) {
	if len(intervals) == 0 || len(intervals) > 32 {
		return nil, fmt.Errorf("listen distribution: expected 1 to 32 intervals")
	}
	profileID := db.ProfileID(ctx)
	if profileID <= 0 {
		return nil, fmt.Errorf("listen distribution: profile required")
	}
	var values []string
	var args []any
	for i, b := range intervals {
		if !b.From.Before(b.To) || (i > 0 && !b.From.Equal(intervals[i-1].To)) {
			return nil, fmt.Errorf("listen distribution: invalid interval %d", i)
		}
		// Aggregate each disjoint indexed range directly, avoiding a temporary GROUP BY tree.
		values = append(values, `SELECT ?, COUNT(*), COALESCE(SUM(COALESCE(l.duration_played, t.duration)), 0)
 FROM listens l LEFT JOIN tracks t ON t.id = l.track_id
 WHERE l.profile_id = ? AND l.listened_at >= ? AND l.listened_at < ?`)
		args = append(args, i, profileID, b.From.Unix(), b.To.Unix())
	}
	rows, err := s.queryContext(ctx, strings.Join(values, " UNION ALL "), args...)
	if err != nil {
		return nil, fmt.Errorf("listen distribution: %w", err)
	}
	defer rows.Close()
	result := make([]db.ListenDistribution, len(intervals))
	for rows.Next() {
		var id int
		var item db.ListenDistribution
		if err := rows.Scan(&id, &item.Listens, &item.Seconds); err != nil {
			return nil, fmt.Errorf("listen distribution: scan: %w", err)
		}
		result[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listen distribution: rows: %w", err)
	}
	return result, nil
}
