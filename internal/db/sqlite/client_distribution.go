package sqlite

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// ClientDistribution groups final listens by the declared client column in the interval.
// The empty string is a valid client value ("not informed") and is kept as its own group.
func (s *Sqlite) ClientDistribution(ctx context.Context, tf db.Timeframe) ([]db.ClientCount, error) {
	if db.ProfileID(ctx) <= 0 {
		return nil, fmt.Errorf("client distribution: profile required")
	}
	// ISSUE-302: clip every range, including all-time, to the reliable dated cutoff so the
	// category sum matches the dated total of the temporal charts (study 094, section 7).
	from, to := db.StatisticsTimeRange(tf)
	from = db.DatedListenFrom(from)
	// No ORDER BY here: the presentation sorts in Go, and the planner's ORDER BY temp b-tree
	// cost about as much as the whole scan on multi-million histories (see the measurements).
	rows, err := s.db.QueryContext(ctx, `SELECT client,COUNT(*) FROM listens
WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY client`, db.ProfileID(ctx), from.Unix(), to.Unix())
	if err != nil {
		return nil, fmt.Errorf("client distribution: %w", err)
	}
	defer rows.Close()
	var result []db.ClientCount
	for rows.Next() {
		var row db.ClientCount
		if err := rows.Scan(&row.Client, &row.Count); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("client distribution: rows: %w", err)
	}
	return result, nil
}
