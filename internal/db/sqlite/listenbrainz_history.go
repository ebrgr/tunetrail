package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/ebrgr/tunetrail/internal/db"
)

// listenMetaColumns projects the catalog fields that the wire track_metadata and the
// derived recording MSID need. History reads, the feedback catalog and delete-listen
// matching must select exactly these columns in this order, so the MSID never diverges
// between what the API returns and what a delete matches (ISSUE-353).
const listenMetaColumns = `COALESCE(o.presented_title,(SELECT alias FROM track_aliases WHERE track_id=o.legacy_track_id AND is_primary=1 ORDER BY alias LIMIT 1),''),
 rec.musicbrainz_id,` + listenDurationMS + `,
 (SELECT alias FROM release_aliases WHERE release_id=o.release_id AND is_primary=1 ORDER BY alias LIMIT 1),
 r.musicbrainz_id,o.track_number,o.disc_number,o.track_mbid`

// listenMetaRow carries one projected listen row of listenMetaColumns.
type listenMetaRow struct {
	at                                     int64
	id                                     int32
	title                                  string
	recording, release, releaseID, trackID sql.NullString
	duration, number, disc                 sql.NullInt64
}

// ListenBrainzHistory uses SELECTs in one snapshot; no receipt or original submission is exposed.
func (s *Sqlite) ListenBrainzHistory(ctx context.Context, minTS, maxTS *int64, count int) (*db.ListenBrainzHistory, error) {
	return s.listenBrainzHistory(ctx, minTS, maxTS, count, false, nil)
}

// listenBrainzHistory also projects each heard occurrence once for feedback identity resolution.
func (s *Sqlite) listenBrainzHistory(ctx context.Context, minTS, maxTS *int64, count int, catalog bool, only []int32) (*db.ListenBrainzHistory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	page := &db.ListenBrainzHistory{Listens: make([]map[string]any, 0)}
	// The history bounds scan every listen, and catalog callers never read them.
	if !catalog {
		if err = tx.QueryRowContext(ctx, `SELECT coalesce(min(listened_at),0),coalesce(max(listened_at),0) FROM listens WHERE profile_id=? AND listened_at>=?`, db.ProfileID(ctx), db.DatedListenStart).Scan(&page.Oldest, &page.Latest); err != nil {
			return nil, err
		}
	}
	where := ` WHERE l.profile_id=? AND l.listened_at>=?`
	args := []any{db.ProfileID(ctx), db.DatedListenStart}
	if catalog {
		where = ` WHERE l.profile_id=?`
		args = []any{db.ProfileID(ctx)}
	}
	source := "listens l"
	// Restrict the catalog to the requested occurrences (ISSUE-360); nil means all.
	if only != nil {
		ids, err := json.Marshal(only)
		if err != nil {
			return nil, err
		}
		// Left alone, the planner walks the whole profile history in time order.
		source += " INDEXED BY idx_listens_profile_track"
		where += ` AND l.track_id IN (SELECT value FROM json_each(?))`
		args = append(args, string(ids))
	}
	direction := "DESC"
	if minTS != nil {
		where += ` AND l.listened_at>?`
		args = append(args, *minTS)
		direction = "ASC"
	}
	if maxTS != nil {
		where += ` AND l.listened_at<?`
		args = append(args, *maxTS)
	}

	// Report the event duration even when its occurrence has no legacy track.
	// Match the existing history's total order. min_ts selects the nearest newer page before reversal.
	order := ` ORDER BY l.listened_at ` + direction + `,l.track_id ` + direction + `,l.event_id ` + direction
	projection := `SELECT l.listened_at,o.id,` + listenMetaColumns
	if catalog {
		projection = `SELECT DISTINCT 0,o.id,` + listenMetaColumns
	}
	entries, err := readListenMetaRows(ctx, tx, projection+`
 FROM (SELECT * FROM `+source+where+order+` LIMIT ?) l
 JOIN occurrences o ON o.id=l.track_id JOIN recordings rec ON rec.id=o.recording_id
 LEFT JOIN releases r ON r.id=o.release_id`+order, append(args, count)...)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		meta, err := s.listenMetadata(ctx, tx, e)
		if err != nil {
			return nil, err
		}
		// The local history has no insertion timestamp; upstream uses zero when it is unknown.
		item := map[string]any{"listened_at": e.at, "inserted_at": int64(0), "track_metadata": meta}
		if catalog {
			item["occurrence_id"] = e.id
		}
		page.Listens = append(page.Listens, item)
	}
	if minTS != nil {
		slices.Reverse(page.Listens)
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return page, nil
}

// readListenMetaRows consumes the ordered projection before the connection reads artist credits.
func readListenMetaRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]listenMetaRow, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var entries []listenMetaRow
	for rows.Next() {
		var e listenMetaRow
		if err = rows.Scan(&e.at, &e.id, &e.title, &e.recording, &e.duration, &e.release, &e.releaseID, &e.number, &e.disc, &e.trackID); err != nil {
			rows.Close()
			return nil, err
		}
		entries = append(entries, e)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	return entries, nil
}

// listenMetadata reads the ordered artist credits for one projected row.
func (s *Sqlite) listenMetadata(ctx context.Context, tx *sql.Tx, e listenMetaRow) (map[string]any, error) {
	credits, err := tx.QueryContext(ctx, occurrenceArtistCreditCTE+`SELECT name,(SELECT musicbrainz_id FROM artists WHERE id=named.id) FROM named WHERE name IS NOT NULL ORDER BY is_primary DESC,position,name`, e.id, e.id)
	if err != nil {
		return nil, err
	}
	artist := ""
	ids := []string{}
	for credits.Next() {
		var name string
		var id sql.NullString
		if err := credits.Scan(&name, &id); err != nil {
			credits.Close()
			return nil, err
		}
		if artist != "" {
			artist += ", "
		}
		artist += name
		if id.Valid {
			ids = append(ids, id.String)
		}
	}
	if err := credits.Err(); err != nil {
		credits.Close()
		return nil, err
	}
	if err := credits.Close(); err != nil {
		return nil, err
	}
	return listenTrackMetadata(e, artist, ids), nil
}

// listenTrackMetadata shares the same wire fields across history, deletion and feedback.
func listenTrackMetadata(e listenMetaRow, artist string, ids []string) map[string]any {
	info := map[string]any{}
	for k, v := range map[string]sql.NullString{"recording_mbid": e.recording, "release_mbid": e.releaseID, "track_mbid": e.trackID} {
		if v.Valid {
			info[k] = v.String
		}
	}
	if len(ids) > 0 {
		info["artist_mbids"] = ids
	}
	if e.duration.Valid && e.duration.Int64 > 0 {
		info["duration_ms"] = e.duration.Int64
	}
	if e.number.Valid {
		info["tracknumber"] = strconv.FormatInt(e.number.Int64, 10)
	}
	if e.disc.Valid {
		info["discnumber"] = strconv.FormatInt(e.disc.Int64, 10)
	}
	meta := map[string]any{"track_name": e.title, "artist_name": artist, "additional_info": info}
	// The Pano client treats mbid_mapping as the primary source for the
	// recording, release (album art) and artist MBIDs, so mirror what the
	// submission adapter would have stored without exposing cached enrichment.
	mapping := map[string]any{}
	if e.recording.Valid {
		mapping["recording_mbid"] = e.recording.String
	}
	if e.releaseID.Valid {
		mapping["release_mbid"] = e.releaseID.String
	}
	if len(ids) > 0 {
		mapping["artist_mbids"] = ids
	}
	if len(mapping) > 0 {
		meta["mbid_mapping"] = mapping
	}
	if e.release.Valid {
		meta["release_name"] = e.release.String
	}
	return meta
}
