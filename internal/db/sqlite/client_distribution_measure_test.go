package sqlite

import (
	"sort"
	"strings"
	"testing"
	"time"
)

type durations struct {
	median, p95, max time.Duration
}

func sample(t *testing.T, query func() time.Duration, n int) durations {
	t.Helper()
	all := make([]time.Duration, n)
	for i := range all {
		all[i] = query()
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	return durations{median: all[n/2], p95: all[n*95/100], max: all[n-1]}
}

// planOf reads the SQLite planner description for the production query shape.
func planOf(t *testing.T, s *Sqlite, query string, args ...any) string {
	t.Helper()
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	// An interrupted read would return a partial plan.
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, " · ")
}
