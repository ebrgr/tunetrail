package sqlite

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// RewindGenreListens returns the profile's dated listens of the period by instant and
// preferred genre (ISSUE-367). Preference follows MetadataCharts: manual values win, then
// the closest scope (occurrence, release, artist); only kind='genre' counts. A listen is
// split evenly over the genres of its track, so the weights add up to covered listens.
// Instants stay raw: the caller groups them into civil months of the profile timezone.
func (s *Sqlite) RewindGenreListens(ctx context.Context, tf db.Timeframe) (*db.GenreListens, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 {
		return nil, fmt.Errorf("rewind genres: profile required")
	}
	from, to := db.StatisticsTimeRange(tf)
	// Undated imports have no month, also in all time: they stay out of the series and
	// of the coverage total.
	from = db.DatedListenFrom(from)
	out := &db.GenreListens{}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ?`,
		profile, from.Unix(), to.Unix()).Scan(&out.Total); err != nil {
		return nil, fmt.Errorf("rewind genres total: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `WITH
 heard AS MATERIALIZED (SELECT track_id,listened_at t,count(*) n FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id,listened_at),
 played AS MATERIALIZED (SELECT DISTINCT track_id FROM heard),
 candidates AS (
 SELECT p.track_id,m.value,src.source,0 level FROM played p JOIN descriptive_metadata m ON m.occurrence_id=p.track_id AND m.profile_id=? AND m.kind='genre' JOIN metadata_sources src ON src.id=m.source_id
 UNION ALL
 SELECT p.track_id,m.value,src.source,1 FROM played p JOIN occurrences o ON o.id=p.track_id JOIN descriptive_metadata m ON m.release_id=o.release_id AND m.profile_id=? AND m.kind='genre' JOIN metadata_sources src ON src.id=m.source_id
 UNION ALL
 SELECT p.track_id,m.value,src.source,2 FROM played p JOIN (SELECT track_id,artist_id FROM artist_tracks UNION SELECT occurrence_id,artist_id FROM occurrence_credits WHERE artist_id IS NOT NULL) a ON a.track_id=p.track_id JOIN descriptive_metadata m ON m.artist_id=a.artist_id AND m.profile_id=? AND m.kind='genre' JOIN metadata_sources src ON src.id=m.source_id
 ), ranked AS (
 SELECT *,dense_rank() OVER(PARTITION BY track_id ORDER BY CASE WHEN source='manual' THEN 0 ELSE 1 END,level) preference FROM candidates
 ), genres AS (
 SELECT DISTINCT track_id,lower(trim(value)) genre FROM ranked WHERE preference=1
 ), weighted AS (
 SELECT track_id,genre,1.0/count(*) OVER(PARTITION BY track_id) w FROM genres
 ) SELECT h.t,w.genre,sum(h.n*w.w) FROM heard h JOIN weighted w ON w.track_id=h.track_id GROUP BY h.t,w.genre ORDER BY h.t,w.genre`,
		profile, from.Unix(), to.Unix(), profile, profile, profile)
	if err != nil {
		return nil, fmt.Errorf("rewind genres: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row db.GenreListen
		if err := rows.Scan(&row.ListenedAt, &row.Genre, &row.Weight); err != nil {
			return nil, fmt.Errorf("rewind genres row: %w", err)
		}
		out.Rows = append(out.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rewind genres rows: %w", err)
	}
	return out, nil
}

// RewindArtistListens returns the profile's dated listens of the period by instant and
// credited artist name (ISSUE-367), with the credit rules of the artist evolution:
// catalog credits plus per-occurrence credits, aliases folded by lower-case name.
func (s *Sqlite) RewindArtistListens(ctx context.Context, tf db.Timeframe) ([]db.ArtistListen, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 {
		return nil, fmt.Errorf("rewind artists: profile required")
	}
	from, to := db.StatisticsTimeRange(tf)
	from = db.DatedListenFrom(from) // undated listens would start the phases in 1970
	rows, err := s.db.QueryContext(ctx, `WITH credits AS (
  SELECT at.track_id,awn.name FROM artist_tracks at JOIN artists_with_name awn ON awn.id=at.artist_id
  UNION SELECT occurrence_id,COALESCE((SELECT alias FROM artist_aliases WHERE artist_id=c.artist_id AND is_primary=1 ORDER BY alias LIMIT 1),name) FROM occurrence_credits c
 ) SELECT l.listened_at,min(rel.name),count(*) FROM listens l JOIN credits rel ON rel.track_id=l.track_id
 WHERE l.profile_id=? AND l.listened_at BETWEEN ? AND ? GROUP BY l.listened_at,lower(rel.name) ORDER BY l.listened_at,lower(rel.name)`,
		profile, from.Unix(), to.Unix())
	if err != nil {
		return nil, fmt.Errorf("rewind artists: %w", err)
	}
	defer rows.Close()
	out := []db.ArtistListen{}
	for rows.Next() {
		var row db.ArtistListen
		if err := rows.Scan(&row.ListenedAt, &row.Artist, &row.Count); err != nil {
			return nil, fmt.Errorf("rewind artists row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rewind artists rows: %w", err)
	}
	return out, nil
}
