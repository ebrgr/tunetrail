package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
)

// scopedRead gives the first anonymous parameter to the profile CTE. Scoped
// statements use anonymous parameters for their own arguments, which follow it.
func scopedRead(id int32, query string) string {
	if id <= 0 {
		return query
	}
	const scope = "listens AS (SELECT * FROM main.listens WHERE profile_id = ?)"
	q := strings.TrimSpace(query)
	const recursive = "WITH RECURSIVE "
	const with = "WITH "
	if len(q) >= len(recursive) && strings.EqualFold(q[:len(recursive)], recursive) {
		return recursive + scope + ", " + q[len(recursive):]
	}
	if len(q) >= len(with) && strings.EqualFold(q[:len(with)], with) {
		return with + scope + ", " + q[len(with):]
	}
	return with + scope + " " + q
}

// queryContext binds the active profile before any arguments in the statement body.
func (s *Sqlite) queryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	id := db.ProfileID(ctx)
	if id > 0 {
		var scoped [12]any
		scoped[0] = id
		args = append(scoped[:1], args...)
	}
	return s.db.QueryContext(ctx, scopedRead(id, query), args...)
}

// queryRowContext applies the same binding order for single-row reads.
func (s *Sqlite) queryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	id := db.ProfileID(ctx)
	if id > 0 {
		var scoped [12]any
		scoped[0] = id
		args = append(scoped[:1], args...)
	}
	return s.db.QueryRowContext(ctx, scopedRead(id, query), args...)
}

// requireRelated checks the occurrence actually heard by the profile.
func (s *Sqlite) requireRelated(ctx context.Context, kind string, id int32) error {
	// Artist membership probes only that artist's candidate occurrences.
	if db.ProfileID(ctx) <= 0 {
		return nil
	}
	var condition string
	switch kind {
	case "track":
		condition = "l.track_id = ?"
	case "album":
		condition = "t.release_id = ?"
	case "artist":
		condition = "l.track_id IN (SELECT track_id FROM " + occurrenceArtistRelations + " WHERE artist_id=?)"
	default:
		return fmt.Errorf("unknown catalog entity")
	}
	var found bool
	err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM listens l JOIN occurrences t ON t.id=l.track_id WHERE `+condition+`)`, id).Scan(&found)
	if err != nil {
		return err
	}
	if !found {
		return db.ErrNotFound
	}
	return nil
}
