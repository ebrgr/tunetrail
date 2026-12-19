package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
)

// RankPositions ranks the whole interval in opts.Timeframe with the same counts
// and filters as the paginated rankings, then returns the ranks of ids only
// (ISSUE-093). Track IDs are the occurrences a ranking page displays: they are
// matched by recording (and release when grouped by release), because the
// representative occurrence can differ between two intervals.
func (s *Sqlite) RankPositions(ctx context.Context, kind string, opts db.GetItemsOpts, ids []int32) (db.RankPositions, error) {
	result := db.RankPositions{Ranks: map[int32]int64{}}
	if len(ids) == 0 {
		return result, nil
	}
	// Same range rule as the paginated rankings, so undated listens never shift a position.
	t1, t2 := db.StatisticsTimeRange(opts.Timeframe)
	holders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	// Row ID zero carries the group count; catalog IDs start at one.
	const total = " SELECT 0, COUNT(*) FROM Ranked UNION ALL "
	byID := total + "SELECT id, rank FROM Ranked WHERE id IN (" + holders + ")"
	var query string
	var args []any
	switch kind {
	case db.RankArtists:
		query = "WITH " + artistCountsCTE + ", Ranked AS MATERIALIZED (SELECT artist_id AS id, RANK() OVER (ORDER BY listen_count DESC) AS rank FROM ArtistCounts)" + byID
		args = []any{t1.Unix(), t2.Unix()}
	case db.RankAlbums:
		counts := albumCountsCTE
		args = []any{t1.Unix(), t2.Unix()}
		if opts.ArtistID != 0 {
			counts, args = artistAlbumCountsCTE, []any{opts.ArtistID, t1.Unix(), t2.Unix()}
		}
		query = "WITH " + counts + ", Ranked AS MATERIALIZED (SELECT release_id AS id, RANK() OVER (ORDER BY listen_count DESC) AS rank FROM AlbumCounts)" + byID
	case db.RankTracks:
		match := "p.recording_id = cur.recording_id"
		if opts.TrackGrouping == db.TrackByRelease {
			// Standalone occurrences have no release, so NULL must match NULL.
			match += " AND p.release_id IS cur.release_id"
		}
		query, args = trackRankingQuery(opts, t1.Unix(), t2.Unix(),
			// The representative occurrence carries the identity of its whole group.
			" Ranked AS MATERIALIZED (SELECT rep.recording_id, rep.release_id, RANK() OVER (ORDER BY c.listen_count DESC) AS rank"+
				" FROM TrackCounts c JOIN occurrences rep ON rep.id = c.track_id)"+
				total+"SELECT cur.id, p.rank FROM occurrences cur JOIN Ranked p ON "+match+" WHERE cur.id IN ("+holders+")")
	default:
		return result, fmt.Errorf("RankPositions: unsupported ranking %q", kind)
	}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return result, fmt.Errorf("RankPositions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var value int64
		if err := rows.Scan(&id, &value); err != nil {
			return result, fmt.Errorf("RankPositions: scan: %w", err)
		}
		if id == 0 {
			result.Listened = value > 0
			continue
		}
		result.Ranks[id] = value
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("RankPositions: %w", err)
	}
	return result, nil
}
