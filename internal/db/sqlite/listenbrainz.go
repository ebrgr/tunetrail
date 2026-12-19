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

// ListenBrainzStatistics reads totals and items from one SQLite snapshot, then timestamps the calculation.
// The local source is reported honestly; no ClickHouse snapshot is claimed or persisted.
func (s *Sqlite) ListenBrainzStatistics(ctx context.Context, entity string, tf db.Timeframe, count int, offset int64) (*db.ListenBrainzStatistics, error) {
	cte := `WITH OccurrenceCounts AS MATERIALIZED (
 SELECT track_id,count(*) AS listen_count FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id
 ), CreditRows AS (
 SELECT at.track_id,at.artist_id,awn.name FROM artist_tracks at JOIN artists_with_name awn ON awn.id=at.artist_id
 UNION SELECT occurrence_id,artist_id,COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=c.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),name) FROM occurrence_credits c
 ), Entities AS (
 SELECT min(c.track_id) AS id,rel.name AS artist_name,a.musicbrainz_id AS artist_mbid,sum(c.listen_count) AS listen_count
 FROM OccurrenceCounts c JOIN CreditRows rel ON rel.track_id=c.track_id LEFT JOIN artists a ON a.id=rel.artist_id
 GROUP BY lower(rel.name),a.musicbrainz_id)`
	// The Pano client reads the artist_mbids list; the singular key keeps the
	// upstream user_artist_stat shape. Emit both from the same grouped value.
	selectItems := `SELECT json_object('artist_name',artist_name,'artist_mbid',artist_mbid,
  'artist_mbids',CASE WHEN artist_mbid IS NOT NULL THEN json_array(artist_mbid) END,'listen_count',listen_count)
  FROM Entities ORDER BY listen_count DESC,id LIMIT ? OFFSET ?`
	if entity == "recordings" || entity == "releases" {
		// Rank the upstream tuple, not occurrence IDs. Two occurrences with the same
		// title, identity, release and credits contribute to one recording row.
		cte = `WITH OccurrenceCounts AS MATERIALIZED (
   SELECT track_id,count(*) AS listen_count FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id
  ), Details AS (
   SELECT o.id,COALESCE(o.presented_title,t.title,'') AS track_name,rec.musicbrainz_id AS recording_mbid,
    (SELECT alias FROM release_aliases WHERE release_id=o.release_id AND is_primary=1 ORDER BY alias LIMIT 1) AS release_name,
    r.musicbrainz_id AS release_mbid,
    COALESCE((SELECT group_concat(name, ', ') FROM (
     SELECT name FROM ` + occurrenceArtistNamesFor("o.id") + ` ORDER BY artist_id,name)), '') AS artist_name,
    (SELECT json_group_array(musicbrainz_id) FROM (
     SELECT a.musicbrainz_id FROM ` + occurrenceArtistRelations + ` rel JOIN artists a ON a.id=rel.artist_id
     WHERE rel.track_id=o.id AND a.musicbrainz_id IS NOT NULL ORDER BY rel.artist_id)) AS artist_mbids,
    c.listen_count
   FROM OccurrenceCounts c JOIN occurrences o ON o.id=c.track_id
   JOIN recordings rec ON rec.id=o.recording_id LEFT JOIN tracks_with_title t ON t.id=o.legacy_track_id
   LEFT JOIN releases r ON r.id=o.release_id
  )`
		details := cte
		cte += `, Entities AS (
   SELECT min(id) AS id,track_name,recording_mbid,release_name,release_mbid,artist_name,artist_mbids,sum(listen_count) AS listen_count
   FROM Details GROUP BY lower(track_name),recording_mbid,lower(release_name),release_mbid,lower(artist_name),artist_mbids
  )`
		selectItems = `SELECT json_object('track_name',track_name,'recording_mbid',recording_mbid,'release_name',release_name,'release_mbid',release_mbid,
    'artist_name',artist_name,'artist_mbids',json(artist_mbids),'listen_count',listen_count,
    'caa_id',NULL,'caa_release_mbid',NULL,'artists',NULL)
    FROM Entities ORDER BY listen_count DESC,id LIMIT ? OFFSET ?`
		if entity == "releases" {
			// Group album tuples across recordings; unnamed releases are not albums.
			cte = details + `, Entities AS (
              SELECT min(id) AS id,release_name,release_mbid,artist_name,artist_mbids,sum(listen_count) AS listen_count
              FROM Details WHERE release_name IS NOT NULL AND release_name != ''
              GROUP BY lower(release_name),release_mbid,lower(artist_name),artist_mbids
            )`
			selectItems = `SELECT json_object('release_name',release_name,'release_mbid',release_mbid,
              'artist_name',artist_name,'artist_mbids',json(artist_mbids),'listen_count',listen_count,
              'caa_id',NULL,'caa_release_mbid',NULL,'artists',NULL)
              FROM Entities ORDER BY listen_count DESC,id LIMIT ? OFFSET ?`
		}
	} else if entity == "activity_day" || entity == "activity_month" || entity == "activity_year" {
		// Aggregate UTC timestamps once; the handler supplies zero-filled calendar buckets.
		format := "%Y-%m-%d"
		if entity == "activity_month" {
			format = "%Y-%m"
		}
		if entity == "activity_year" {
			format = "%Y"
		}
		cte = `WITH Entities AS (SELECT strftime('` + format + `',listened_at,'unixepoch') AS bucket,
          count(*) AS listen_count FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY bucket)`
		selectItems = `SELECT json_object('bucket',bucket,'listen_count',listen_count) FROM Entities ORDER BY bucket LIMIT ? OFFSET ?`

	} else if entity != "artists" {
		return nil, fmt.Errorf("unsupported ListenBrainz entity %q", entity)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz snapshot: %w", err)
	}
	defer tx.Rollback() // Rollback after Commit is a harmless sql.ErrTxDone.
	snapshot := &db.ListenBrainzStatistics{Items: make([]map[string]any, 0)}
	args := []any{db.ProfileID(ctx), tf.From.Unix(), tf.To.Unix()}
	if err := tx.QueryRowContext(ctx, cte+` SELECT count(*) FROM Entities`, args...).Scan(&snapshot.Total); err != nil {
		return nil, fmt.Errorf("ListenBrainz total: %w", err)
	}
	rows, err := tx.QueryContext(ctx, cte+" "+selectItems, append(args, count, offset)...)
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("ListenBrainz row: %w", err)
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
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("ListenBrainz close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ListenBrainz snapshot commit: %w", err)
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
func (s *Sqlite) ListenBrainzGenreActivity(ctx context.Context, tf db.Timeframe) (*db.ListenBrainzStatistics, error) {
	cte := `WITH heard AS MATERIALIZED (
  SELECT track_id,CAST(strftime('%H',listened_at,'unixepoch') AS INTEGER) AS hour,count(*) AS n
  FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id,hour
  ), candidates AS (
  SELECT h.track_id,h.hour,h.n,m.kind,m.value,src.source,0 AS level,0 AS artist FROM heard h
    JOIN descriptive_metadata m ON m.occurrence_id=h.track_id AND m.profile_id=?
    JOIN metadata_sources src ON src.id=m.source_id
  UNION ALL
  SELECT h.track_id,h.hour,h.n,m.kind,m.value,src.source,1,0 FROM heard h
    JOIN occurrences o ON o.id=h.track_id
    JOIN descriptive_metadata m ON m.release_id=o.release_id AND m.profile_id=?
    JOIN metadata_sources src ON src.id=m.source_id
  UNION ALL
  SELECT h.track_id,h.hour,h.n,m.kind,m.value,src.source,2,a.artist_id FROM heard h
    JOIN (SELECT track_id,artist_id FROM artist_tracks UNION SELECT occurrence_id,artist_id FROM occurrence_credits WHERE artist_id IS NOT NULL) a ON a.track_id=h.track_id
    JOIN descriptive_metadata m ON m.artist_id=a.artist_id AND m.profile_id=?
    JOIN metadata_sources src ON src.id=m.source_id
  ), ranked AS (
  SELECT *,dense_rank() OVER (PARTITION BY track_id,kind,CASE WHEN kind='artist_origin_country' THEN artist ELSE 0 END
    ORDER BY CASE WHEN source='manual' THEN 0 ELSE 1 END,level) AS preference FROM candidates
  ), genre_hours AS (
  SELECT hour,lower(trim(value)) AS genre,sum(n) AS listen_count FROM ranked
    WHERE kind='genre' AND preference=1 GROUP BY hour,lower(trim(value))
  ), top AS (
  SELECT hour,genre,listen_count,row_number() OVER (PARTITION BY hour ORDER BY listen_count DESC,genre) AS rank
    FROM genre_hours
  )`
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity: %w", err)
	}
	defer tx.Rollback() // Rollback after Commit is a harmless sql.ErrTxDone.
	snapshot := &db.ListenBrainzStatistics{Items: make([]map[string]any, 0)}
	args := []any{db.ProfileID(ctx), tf.From.Unix(), tf.To.Unix(), db.ProfileID(ctx), db.ProfileID(ctx), db.ProfileID(ctx)}
	if err := tx.QueryRowContext(ctx, cte+` SELECT count(*) FROM top`, args...).Scan(&snapshot.Total); err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity total: %w", err)
	}
	rows, err := tx.QueryContext(ctx, cte+` SELECT json_object('genre',genre,'hour',hour,'listen_count',listen_count)
  FROM top WHERE rank<=10 ORDER BY genre,hour`, args...)
	if err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("ListenBrainz genre activity row: %w", err)
		}
		var item map[string]any
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("ListenBrainz genre activity item: %w", err)
		}
		snapshot.Items = append(snapshot.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ListenBrainz genre activity commit: %w", err)
	}
	snapshot.LastUpdated = time.Now().UTC().Unix()
	return snapshot, nil
}
