package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/models"
)

// readMetadataCharts weights distinct metadata values by the profile's listens in the interval.
// ISSUE-395: the coverage of each chart and the last listen of each decade's candidate albums are
// computed in one pass each; both used to be subqueries repeated per row.
func (s *Sqlite) readMetadataCharts(ctx context.Context, tf db.Timeframe) ([]db.MetadataChartRow, error) {
	if db.ProfileID(ctx) <= 0 {
		return nil, fmt.Errorf("metadata charts: profile required")
	}
	// Calendar aggregates exclude undated events; all-time totals retain them.
	from, to := db.StatisticsTimeRange(tf)
	rows, err := s.db.QueryContext(ctx, `WITH
 heard AS MATERIALIZED (SELECT track_id,count(*) n,max(listened_at) heard_at FROM listens WHERE profile_id=? AND listened_at BETWEEN ? AND ? GROUP BY track_id),
 candidates AS (
 SELECT h.track_id,h.n,m.kind,m.value,src.source,0 level,0 artist FROM heard h JOIN descriptive_metadata m ON m.occurrence_id=h.track_id AND m.profile_id=? JOIN metadata_sources src ON src.id=m.source_id
 UNION ALL
 SELECT h.track_id,h.n,m.kind,m.value,src.source,1,0 FROM heard h JOIN occurrences o ON o.id=h.track_id JOIN descriptive_metadata m ON m.release_id=o.release_id AND m.profile_id=? JOIN metadata_sources src ON src.id=m.source_id
 UNION ALL
 SELECT h.track_id,h.n,m.kind,m.value,src.source,2,a.artist_id FROM heard h JOIN (SELECT track_id,artist_id FROM artist_tracks UNION SELECT occurrence_id,artist_id FROM occurrence_credits WHERE artist_id IS NOT NULL) a ON a.track_id=h.track_id JOIN descriptive_metadata m ON m.artist_id=a.artist_id AND m.profile_id=? JOIN metadata_sources src ON src.id=m.source_id
 ), ranked AS (
 SELECT *,dense_rank() OVER(PARTITION BY track_id,kind,CASE WHEN kind='artist_origin_country' THEN artist ELSE 0 END ORDER BY CASE WHEN source='manual' THEN 0 ELSE 1 END,level) preference FROM candidates
 ), valueset AS MATERIALIZED (
 SELECT track_id,n,'genres' chart,lower(trim(value)) value FROM ranked WHERE kind='genre' AND preference=1
 UNION
 SELECT track_id,n,'countries',upper(trim(value)) FROM ranked WHERE kind='artist_origin_country' AND preference=1
 UNION
 SELECT track_id,n,'decades',CASE WHEN CAST(substr(value,1,4) AS INTEGER)<1960 THEN 'Pre-1960' ELSE printf('%ds',CAST(substr(value,1,4) AS INTEGER)/10*10) END FROM (
 SELECT *,row_number() OVER(PARTITION BY track_id ORDER BY CASE WHEN source='manual' THEN 0 ELSE 1 END,CASE kind WHEN 'first_recording_date' THEN 0 WHEN 'recording_year' THEN 1 WHEN 'first_release_date' THEN 2 ELSE 3 END,value) date_choice FROM ranked WHERE preference=1 AND kind IN ('first_recording_date','recording_year','first_release_date','release_date') AND substr(value,1,4) GLOB '[0-9][0-9][0-9][0-9]' AND CAST(substr(value,1,4) AS INTEGER)>0
 ) WHERE date_choice=1
 ), album_totals AS (
 SELECT v.value decade,o.release_id,sum(v.n) plays,max(h.heard_at) last_listen FROM valueset v JOIN heard h ON h.track_id=v.track_id JOIN occurrences o ON o.id=v.track_id
 WHERE v.chart='decades' AND o.release_id IS NOT NULL GROUP BY v.value,o.release_id
 ), album_contenders AS (
 SELECT *,max(plays) OVER(PARTITION BY decade) top_plays FROM album_totals
 ), album_winners AS (
 SELECT *,row_number() OVER(PARTITION BY decade ORDER BY last_listen DESC,release_id) position FROM album_contenders WHERE plays=top_plays
 ), covered AS MATERIALIZED (
 SELECT chart,sum(n) plays FROM (SELECT DISTINCT chart,track_id,n FROM valueset) GROUP BY chart
 ) SELECT v.chart,v.value,sum(v.n),c.plays,coalesce(a.release_id,0)
 FROM valueset v JOIN covered c ON c.chart=v.chart LEFT JOIN album_winners a ON v.chart='decades' AND a.decade=v.value AND a.position=1
 GROUP BY v.chart,v.value ORDER BY v.chart,sum(v.n) DESC,v.value`, db.ProfileID(ctx), from.Unix(), to.Unix(), db.ProfileID(ctx), db.ProfileID(ctx), db.ProfileID(ctx))
	if err != nil {
		return nil, fmt.Errorf("metadata charts: %w", err)
	}
	defer rows.Close()
	var result []db.MetadataChartRow
	var albumIDs []int32
	for rows.Next() {
		var v db.MetadataChartRow
		var albumID int32
		if err := rows.Scan(&v.Chart, &v.Value, &v.Count, &v.Covered, &albumID); err != nil {
			return nil, err
		}
		result = append(result, v)
		albumIDs = append(albumIDs, albumID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metadata charts: rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("metadata charts: close: %w", err)
	}
	// Winner headers reuse existing cover routes and omit expensive all-time album statistics.
	albums := map[int32]*models.Album{}
	for i, id := range albumIDs {
		if id <= 0 {
			continue
		}
		album, known := albums[id]
		if !known {
			var err error
			album, err = s.metadataAlbumHeader(ctx, id)
			if err != nil {
				return nil, err
			}
			albums[id] = album
		}
		result[i].Album = album
	}
	return result, nil
}

// metadataAlbumHeader is used only for winners already supported by the profile-scoped aggregate.
func (s *Sqlite) metadataAlbumHeader(ctx context.Context, id int32) (*models.Album, error) {
	var album models.Album
	var image sql.NullString
	var various bool
	err := s.queryRowContext(ctx, `SELECT id,title,image,various_artists FROM releases_with_title WHERE id=?`, id).Scan(&album.ID, &album.Title, &image, &various)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("metadata album header: %w", err)
	}
	album.Image = imageurl.List(ctx, parseNullableUUID(image))
	album.VariousArtists = various
	album.Artists, err = s.artistsForRelease(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("metadata album artists: %w", err)
	}
	return &album, nil
}
