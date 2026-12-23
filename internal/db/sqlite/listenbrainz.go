package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// ListenBrainzListenCount excludes undated legacy events from the timestamped LB universe.
func (s *Sqlite) ListenBrainzListenCount(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM listens WHERE profile_id=? AND listened_at>=?`, db.ProfileID(ctx), db.DatedListenStart).Scan(&count)
	return count, err
}

// occurrenceArtistMBIDsFor lists the known artist MBIDs of one occurrence as a JSON array. Like
// occurrenceArtistNamesFor it searches both credit sources by occurrence, not the whole catalog.
// occurrence is an internal SQL expression, never request text.
func occurrenceArtistMBIDsFor(occurrence string) string {
	return `(SELECT json_group_array(musicbrainz_id) FROM (
     SELECT a.musicbrainz_id FROM (SELECT artist_id FROM artist_tracks WHERE track_id=` + occurrence + `
      UNION SELECT artist_id FROM occurrence_credits WHERE occurrence_id=` + occurrence + `) rel
     JOIN artists a ON a.id=rel.artist_id WHERE a.musicbrainz_id IS NOT NULL ORDER BY rel.artist_id))`
}

// occurrenceArtistLineFor joins the credited names of one occurrence, or ” without credits.
func occurrenceArtistLineFor(occurrence string) string {
	return `COALESCE((SELECT group_concat(name, ', ') FROM (
     SELECT name FROM ` + occurrenceArtistNamesFor(occurrence) + ` ORDER BY artist_id,name)), '')`
}

// ListenBrainzStatistics reads the total and one page of items in a single statement, so both come
// from one snapshot and the aggregate runs once (#63), then timestamps the calculation.
// The local source is reported honestly; no ClickHouse snapshot is claimed or persisted.
func (s *Sqlite) ListenBrainzStatistics(ctx context.Context, entity string, tf db.Timeframe, count int, offset int64) (*db.ListenBrainzStatistics, error) {
	const occurrenceCounts = `WITH OccurrenceCounts AS MATERIALIZED (
 SELECT track_id,count(*) AS listen_count FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id
 )`
	// Each entity defines Entities, its order and the JSON of one row p of the page.
	var cte, order, item string
	switch entity {
	case "artists":
		cte = occurrenceCounts + `, CreditRows AS (
 SELECT at.track_id,at.artist_id,awn.name FROM artist_tracks at JOIN artists_with_name awn ON awn.id=at.artist_id
 UNION SELECT occurrence_id,artist_id,COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=c.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),name) FROM occurrence_credits c
 ), Entities AS MATERIALIZED (
 SELECT min(c.track_id) AS id,rel.name AS artist_name,a.musicbrainz_id AS artist_mbid,sum(c.listen_count) AS listen_count
 FROM OccurrenceCounts c JOIN CreditRows rel ON rel.track_id=c.track_id LEFT JOIN artists a ON a.id=rel.artist_id
 GROUP BY lower(rel.name),a.musicbrainz_id)`
		// Artists credited on the same occurrences tie on both the count and the id.
		order = `listen_count DESC,id,lower(artist_name),artist_mbid`
		// The Pano client reads the artist_mbids list; the singular key keeps the
		// upstream user_artist_stat shape. Emit both from the same grouped value.
		item = `json_object('artist_name',p.artist_name,'artist_mbid',p.artist_mbid,
  'artist_mbids',CASE WHEN p.artist_mbid IS NOT NULL THEN json_array(p.artist_mbid) END,'listen_count',p.listen_count)`
	case "recordings":
		// Rank the upstream tuple, not occurrence IDs. Two occurrences with the same
		// title, identity, release and credits contribute to one recording row.
		// The credits are the expensive part of the tuple and can only split occurrences that
		// agree on everything else, so they are read for those and for the rows of the page.
		// min(id) is the only min/max, so SQLite takes the bare columns from that occurrence.
		cte = occurrenceCounts + `, Heard AS (
   SELECT o.id,COALESCE(o.presented_title,t.alias,'') AS track_name,rec.musicbrainz_id AS recording_mbid,
    (SELECT alias FROM release_aliases WHERE release_id=o.release_id AND is_primary=1 ORDER BY alias LIMIT 1) AS release_name,
    r.musicbrainz_id AS release_mbid,c.listen_count
   FROM OccurrenceCounts c JOIN occurrences o ON o.id=c.track_id
   JOIN recordings rec ON rec.id=o.recording_id LEFT JOIN track_aliases t ON t.track_id=o.legacy_track_id AND t.is_primary=1
   LEFT JOIN releases r ON r.id=o.release_id
  ), Alike AS (
   SELECT *,lower(track_name) AS track_key,lower(release_name) AS release_key,
    count(*) OVER (PARTITION BY lower(track_name),recording_mbid,lower(release_name),release_mbid) AS members
   FROM Heard
  ), Entities AS MATERIALIZED (
   SELECT min(id) AS id,track_name,recording_mbid,release_name,release_mbid,sum(listen_count) AS listen_count
   FROM Alike GROUP BY track_key,recording_mbid,release_key,release_mbid,
    CASE WHEN members>1 THEN lower(` + occurrenceArtistLineFor("Alike.id") + `) END,
    CASE WHEN members>1 THEN ` + occurrenceArtistMBIDsFor("Alike.id") + ` END
  )`
		order = `listen_count DESC,id`
		item = `json_object('track_name',p.track_name,'recording_mbid',p.recording_mbid,'release_name',p.release_name,'release_mbid',p.release_mbid,
    'artist_name',` + occurrenceArtistLineFor("p.id") + `,'artist_mbids',json(` + occurrenceArtistMBIDsFor("p.id") + `),'listen_count',p.listen_count,
    'caa_id',NULL,'caa_release_mbid',NULL,'artists',NULL)`
	case "releases":
		// Group album tuples across recordings; unnamed releases are not albums. Most albums
		// have several occurrences whose credits may differ, so all credits are read first.
		// The title join adds no column: an occurrence with two primary titles counts twice,
		// as it does in the recordings.
		cte = occurrenceCounts + `, Details AS MATERIALIZED (
   SELECT o.id,
    (SELECT alias FROM release_aliases WHERE release_id=o.release_id AND is_primary=1 ORDER BY alias LIMIT 1) AS release_name,
    r.musicbrainz_id AS release_mbid,
    ` + occurrenceArtistLineFor("o.id") + ` AS artist_name,
    ` + occurrenceArtistMBIDsFor("o.id") + ` AS artist_mbids,
    c.listen_count
   FROM OccurrenceCounts c JOIN occurrences o ON o.id=c.track_id
   LEFT JOIN track_aliases t ON t.track_id=o.legacy_track_id AND t.is_primary=1
   LEFT JOIN releases r ON r.id=o.release_id
  ), Entities AS MATERIALIZED (
   SELECT min(id) AS id,release_name,release_mbid,artist_name,artist_mbids,sum(listen_count) AS listen_count
   FROM Details WHERE release_name IS NOT NULL AND release_name != ''
   GROUP BY lower(release_name),release_mbid,lower(artist_name),artist_mbids
  )`
		order = `listen_count DESC,id`
		item = `json_object('release_name',p.release_name,'release_mbid',p.release_mbid,
    'artist_name',p.artist_name,'artist_mbids',json(p.artist_mbids),'listen_count',p.listen_count,
    'caa_id',NULL,'caa_release_mbid',NULL,'artists',NULL)`
	case "activity_day", "activity_month", "activity_year":
		// Aggregate UTC timestamps once; the handler supplies zero-filled calendar buckets.
		format := map[string]string{"activity_day": "%Y-%m-%d", "activity_month": "%Y-%m", "activity_year": "%Y"}[entity]
		cte = `WITH Entities AS MATERIALIZED (SELECT strftime('` + format + `',listened_at,'unixepoch') AS bucket,
          count(*) AS listen_count FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY bucket)`
		order = `bucket`
		item = `json_object('bucket',p.bucket,'listen_count',p.listen_count)`
	default:
		return nil, fmt.Errorf("unsupported ListenBrainz entity %q", entity)
	}
	// The outer join returns the total even when the page is empty: one row without an item.
	query := cte + `, Page AS (SELECT * FROM Entities ORDER BY ` + order + ` LIMIT ? OFFSET ?)
  SELECT (SELECT count(*) FROM Entities),CASE WHEN p.listen_count IS NOT NULL THEN ` + item + ` END
  FROM (SELECT 1) LEFT JOIN Page p ON true ORDER BY ` + order
	return s.listenBrainzSnapshot(ctx, query, db.ProfileID(ctx), tf.From.Unix(), tf.To.Unix(), count, offset)
}

// listenBrainzSnapshot runs one statement whose rows carry the total and one JSON item, or NULL
// when only the total is known. Without rows the total is zero.
func (s *Sqlite) listenBrainzSnapshot(ctx context.Context, query string, args ...any) (*db.ListenBrainzStatistics, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz statistics: %w", err)
	}
	defer rows.Close()
	snapshot := &db.ListenBrainzStatistics{Items: make([]map[string]any, 0)}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&snapshot.Total, &data); err != nil {
			return nil, fmt.Errorf("ListenBrainz row: %w", err)
		}
		if data == nil {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("ListenBrainz item: %w", err)
		}
		snapshot.Items = append(snapshot.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListenBrainz rows: %w", err)
	}
	snapshot.LastUpdated = time.Now().UTC().Unix()
	return snapshot, nil
}

// evolutionUnitFormat selects the SQLite strftime format for the artist
// evolution bucket; the handler turns the raw bucket into upstream tokens.
var evolutionUnitFormat = map[string]string{
	"weekday":  "%w",
	"monthday": "%d",
	"month":    "%m",
	"year":     "%Y",
}

// ListenBrainzArtistEvolution groups dated listens by time bucket and credited
// artist. Rows are raw, like the upstream Spark rows: a combination only
// appears when it has listens, and unknown artists keep a null MBID. The same
// credit rules as the artist ranking apply, so aliases and per-occurrence
// credits contribute their names without fabricating catalog identities.
func (s *Sqlite) ListenBrainzArtistEvolution(ctx context.Context, tf db.Timeframe, unit string) (*db.ListenBrainzStatistics, error) {
	format, ok := evolutionUnitFormat[unit]
	if !ok {
		return nil, fmt.Errorf("unsupported ListenBrainz evolution unit %q", unit)
	}
	cte := `WITH OccurrenceCounts AS MATERIALIZED (
  SELECT track_id,strftime('` + format + `',listened_at,'unixepoch') AS bucket,count(*) AS listen_count
  FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id,bucket
 ), CreditRows AS (
  SELECT at.track_id,at.artist_id,awn.name FROM artist_tracks at JOIN artists_with_name awn ON awn.id=at.artist_id
  UNION SELECT occurrence_id,artist_id,COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=c.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),name) FROM occurrence_credits c
 ), Entities AS (
  SELECT c.bucket,rel.name AS artist_name,a.musicbrainz_id AS artist_mbid,sum(c.listen_count) AS listen_count
  FROM OccurrenceCounts c JOIN CreditRows rel ON rel.track_id=c.track_id LEFT JOIN artists a ON a.id=rel.artist_id
  GROUP BY c.bucket,lower(rel.name),a.musicbrainz_id
 )`
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution: %w", err)
	}
	defer tx.Rollback() // Rollback after Commit is a harmless sql.ErrTxDone.
	snapshot := &db.ListenBrainzStatistics{Items: make([]map[string]any, 0)}
	args := []any{db.ProfileID(ctx), tf.From.Unix(), tf.To.Unix()}
	if err := tx.QueryRowContext(ctx, cte+` SELECT count(*) FROM Entities`, args...).Scan(&snapshot.Total); err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution total: %w", err)
	}
	rows, err := tx.QueryContext(ctx, cte+` SELECT json_object('bucket',bucket,'artist_name',artist_name,'artist_mbid',artist_mbid,'listen_count',listen_count)
  FROM Entities ORDER BY bucket,artist_name,artist_mbid`, args...)
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("ListenBrainz evolution row: %w", err)
		}
		var item map[string]any
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("ListenBrainz evolution item: %w", err)
		}
		snapshot.Items = append(snapshot.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ListenBrainz evolution commit: %w", err)
	}
	snapshot.LastUpdated = time.Now().UTC().Unix()
	return snapshot, nil
}

// ListenBrainzDailyActivity groups dated listens by UTC weekday and hour; the
// handler owns the upstream zero-filled 7x24 grid.
func (s *Sqlite) ListenBrainzDailyActivity(ctx context.Context, tf db.Timeframe) (*db.ListenBrainzStatistics, error) {
	cte := `WITH Entities AS (
  SELECT CAST(strftime('%w',listened_at,'unixepoch') AS INTEGER) AS weekday,
    CAST(strftime('%H',listened_at,'unixepoch') AS INTEGER) AS hour,count(*) AS listen_count
  FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY weekday,hour)`
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity: %w", err)
	}
	defer tx.Rollback() // Rollback after Commit is a harmless sql.ErrTxDone.
	snapshot := &db.ListenBrainzStatistics{Items: make([]map[string]any, 0)}
	args := []any{db.ProfileID(ctx), tf.From.Unix(), tf.To.Unix()}
	if err := tx.QueryRowContext(ctx, cte+` SELECT count(*) FROM Entities`, args...).Scan(&snapshot.Total); err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity total: %w", err)
	}
	rows, err := tx.QueryContext(ctx, cte+` SELECT json_object('weekday',weekday,'hour',hour,'listen_count',listen_count)
  FROM Entities ORDER BY weekday,hour`, args...)
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("ListenBrainz daily activity row: %w", err)
		}
		var item map[string]any
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("ListenBrainz daily activity item: %w", err)
		}
		snapshot.Items = append(snapshot.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ListenBrainz daily activity commit: %w", err)
	}
	snapshot.LastUpdated = time.Now().UTC().Unix()
	return snapshot, nil
}

// ListenBrainzGenreActivity groups dated listens by UTC hour and the preferred
// genre of their occurrence, reusing the web genre chart rules: manual values
// win, then the closest scope (occurrence, release, artist), and only
// kind='genre' qualifies. The top ten genres per hour survive, mirroring the
// upstream Spark cutoff; ties break alphabetically for stable local rows.
// The preference does not depend on the hour, so it is decided once per occurrence and joined
// with its hours afterwards; the total of all genre hours comes from the same pass (#63).
func (s *Sqlite) ListenBrainzGenreActivity(ctx context.Context, tf db.Timeframe) (*db.ListenBrainzStatistics, error) {
	// A genre given by two sources or two artists of the same preference counts twice, as in the
	// web chart. CROSS JOIN keeps the reads starting from what was heard, not from the catalog.
	const query = `WITH heard AS MATERIALIZED (
  SELECT track_id,CAST(strftime('%H',listened_at,'unixepoch') AS INTEGER) AS hour,count(*) AS n
  FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id,hour
  ), occurrence AS MATERIALIZED (
  SELECT DISTINCT track_id FROM heard
  ), credits AS (
  SELECT h.track_id,a.artist_id FROM occurrence h CROSS JOIN artist_tracks a ON a.track_id=h.track_id
  UNION SELECT h.track_id,c.artist_id FROM occurrence h CROSS JOIN occurrence_credits c ON c.occurrence_id=h.track_id WHERE c.artist_id IS NOT NULL
  ), candidates AS (
  SELECT h.track_id,m.value,m.source_id,0 AS level FROM occurrence h
    CROSS JOIN descriptive_metadata m ON m.occurrence_id=h.track_id AND m.profile_id=? AND m.kind='genre'
  UNION ALL
  SELECT h.track_id,m.value,m.source_id,1 FROM occurrence h CROSS JOIN occurrences o ON o.id=h.track_id
    CROSS JOIN descriptive_metadata m ON m.release_id=o.release_id AND m.profile_id=? AND m.kind='genre'
  UNION ALL
  SELECT a.track_id,m.value,m.source_id,2 FROM credits a
    CROSS JOIN descriptive_metadata m ON m.artist_id=a.artist_id AND m.profile_id=? AND m.kind='genre'
  ), ranked AS MATERIALIZED (
  SELECT c.track_id,lower(trim(c.value)) AS genre,dense_rank() OVER (PARTITION BY c.track_id
    ORDER BY CASE WHEN src.source='manual' THEN 0 ELSE 1 END,c.level) AS preference
    FROM candidates c JOIN metadata_sources src ON src.id=c.source_id
  ), genre_hours AS (
  SELECT h.hour,r.genre,sum(h.n) AS listen_count FROM ranked r CROSS JOIN heard h ON h.track_id=r.track_id
    WHERE r.preference=1 GROUP BY h.hour,r.genre
  ), top AS (
  SELECT hour,genre,listen_count,row_number() OVER (PARTITION BY hour ORDER BY listen_count DESC,genre) AS rank,
    count(*) OVER () AS total FROM genre_hours
  )
  SELECT total,json_object('genre',genre,'hour',hour,'listen_count',listen_count)
  FROM top WHERE rank<=10 ORDER BY genre,hour`
	// Every hour keeps its first genre, so the total is only missing when it is zero.
	profile := db.ProfileID(ctx)
	return s.listenBrainzSnapshot(ctx, query, profile, tf.From.Unix(), tf.To.Unix(), profile, profile, profile)
}
