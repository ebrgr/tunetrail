package sqlite

import (
	"context"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// NewTrackDiscovery groups by recording, retaining a stable heard occurrence for its link.
func (s *Sqlite) NewTrackDiscovery(ctx context.Context, tf db.Timeframe) (db.Discovery, error) {
	return s.recordingReleaseDiscovery(ctx, tf, false)
}

// NewAlbumDiscovery excludes unknown releases rather than inventing an album identity.
func (s *Sqlite) NewAlbumDiscovery(ctx context.Context, tf db.Timeframe) (db.Discovery, error) {
	return s.recordingReleaseDiscovery(ctx, tf, true)
}

// recordingReleaseDiscovery shares each candidate set between the count and the leader.
func (s *Sqlite) recordingReleaseDiscovery(ctx context.Context, tf db.Timeframe, album bool) (db.Discovery, error) {
	from, to := db.StatisticsTimeRange(tf)
	identity, representative := "recording_id", "MIN(o.id)"
	if album {
		identity, representative = "release_id", "o.release_id"
	}
	query := `WITH candidates AS (
 SELECT o.` + identity + ` AS identity, ` + representative + ` AS id, COUNT(*) AS plays
 FROM listens l JOIN occurrences o ON o.id=l.track_id
 WHERE l.listened_at BETWEEN ? AND ? AND o.` + identity + ` IS NOT NULL
 GROUP BY o.` + identity + `
 ), discoveries AS (
 SELECT * FROM candidates c WHERE NOT EXISTS (
 SELECT 1 FROM occurrences prior JOIN main.listens l2 ON l2.track_id=prior.id
 WHERE prior.` + identity + `=c.identity AND l2.listened_at < ? AND (? <= 0 OR l2.profile_id=?)
 )), leader AS MATERIALIZED (
 SELECT id,plays FROM discoveries ORDER BY plays DESC,identity LIMIT 1
 ) SELECT (SELECT COUNT(*) FROM candidates),COUNT(*),
 COALESCE((SELECT id FROM leader),0),COALESCE((SELECT plays FROM leader),0) FROM discoveries`
	var result db.Discovery
	err := s.queryRowContext(ctx, query, from.Unix(), to.Unix(), from.Unix(), db.ProfileID(ctx), db.ProfileID(ctx)).Scan(&result.Unique, &result.Count, &result.ID, &result.Plays)
	if err != nil {
		return result, fmt.Errorf("read discovery: %w", err)
	}
	return result, nil
}

// NewArtistDiscovery preserves undated evidence across every credited occurrence of each artist.
func (s *Sqlite) NewArtistDiscovery(ctx context.Context, tf db.Timeframe) (db.Discovery, error) {
	from, to := db.StatisticsTimeRange(tf)
	var result db.Discovery
	err := s.queryRowContext(ctx, `WITH first_listens AS MATERIALIZED (
 SELECT track_id, MIN(listened_at) AS first_listen FROM listens GROUP BY track_id
 ), new_artists AS (
 SELECT a.artist_id FROM first_listens l JOIN `+occurrenceArtistRelations+` a ON a.track_id=l.track_id
 GROUP BY a.artist_id HAVING MIN(first_listen) BETWEEN ? AND ?
 ), period_occurrences AS MATERIALIZED (
 SELECT track_id,COUNT(*) AS plays FROM listens WHERE listened_at BETWEEN ? AND ? GROUP BY track_id
 ), candidates AS MATERIALIZED (
 SELECT a.artist_id AS id,SUM(l.plays) AS plays FROM period_occurrences l
 JOIN `+occurrenceArtistRelations+` a ON a.track_id=l.track_id GROUP BY a.artist_id
 ), discoveries AS MATERIALIZED (
 SELECT c.* FROM candidates c JOIN new_artists n ON n.artist_id=c.id
 ), leader AS MATERIALIZED (
 SELECT id,plays FROM discoveries ORDER BY plays DESC,id LIMIT 1
 ) SELECT (SELECT COUNT(*) FROM candidates),COUNT(*),
 COALESCE((SELECT id FROM leader),0),COALESCE((SELECT plays FROM leader),0) FROM discoveries`,
		from.Unix(), to.Unix(), from.Unix(), to.Unix()).Scan(&result.Unique, &result.Count, &result.ID, &result.Plays)
	if err != nil {
		return result, fmt.Errorf("read artist discovery: %w", err)
	}
	return result, nil
}
