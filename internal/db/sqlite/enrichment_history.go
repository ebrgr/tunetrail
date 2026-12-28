package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

const historicalSource = "enrichment-history"

// historyScan finds the next listened occurrence without an enrichment job. ISSUE-401: the
// occurrence index is forced because, on a database without planner statistics, SQLite walked
// every ingest event of the profile for each listen, which kept an idle server busy.
const historyScan = `SELECT DISTINCT l.profile_id,l.track_id FROM listens l
 WHERE (l.profile_id,l.track_id)>(?1,?2) AND NOT EXISTS(
 SELECT 1 FROM ingest_events e INDEXED BY idx_ingest_occurrence JOIN enrichment_jobs j USING(receipt_id)
 WHERE e.profile_id=l.profile_id AND e.occurrence_id=l.track_id AND j.state<>'disabled')
 ORDER BY l.profile_id,l.track_id LIMIT 1`

// historyAlbumScan finds the next occurrence of one album that the profile listened to and that has
// no enrichment job (#85). Both indexes are forced for the reason given above: the search must stay
// inside the album and never walk the listens or the events of the profile.
const historyAlbumScan = `SELECT o.id FROM occurrences o INDEXED BY idx_occurrences_release
 WHERE o.release_id=?2 AND o.id>?3
 AND EXISTS(SELECT 1 FROM listens l INDEXED BY idx_listens_profile_track WHERE l.profile_id=?1 AND l.track_id=o.id)
 AND NOT EXISTS(SELECT 1 FROM ingest_events e INDEXED BY idx_ingest_occurrence JOIN enrichment_jobs j USING(receipt_id)
 WHERE e.profile_id=?1 AND e.occurrence_id=o.id AND j.state<>'disabled')
 ORDER BY o.id LIMIT 1`

// historyAlbum is the album whose remaining occurrences are admitted before the scan moves on, so
// that its tracks run one after the other and share what the providers keep per album (#85).
// after is the last occurrence taken from it. It is only a hint: a restart loses it, and the scan
// then finds the rest of the album again.
type historyAlbum struct {
	profile        int32
	release, after int64
}

// nextHistoricalOccurrence continues the album being admitted and, once it has nothing left, takes
// the next occurrence in scan order (#85). inAlbum says which of the two cursors found it.
func (s *Sqlite) nextHistoricalOccurrence(ctx context.Context) (profile int32, occurrence int64, inAlbum bool, err error) {
	if album := s.historyAlbum; album.release != 0 {
		err = s.db.QueryRowContext(ctx, historyAlbumScan, album.profile, album.release, album.after).Scan(&occurrence)
		if err == nil {
			return album.profile, occurrence, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, false, err
		}
		s.historyAlbum = historyAlbum{}
	}
	err = s.db.QueryRowContext(ctx, historyScan, s.historyProfile, s.historyOccurrence).Scan(&profile, &occurrence)
	return profile, occurrence, false, err
}

// historyCovered rechecks one occurrence under the writer lock, with the same forced index
// so the lock is not held during a walk of the profile's events (ISSUE-401).
const historyCovered = `SELECT EXISTS(SELECT 1 FROM ingest_events e INDEXED BY idx_ingest_occurrence JOIN enrichment_jobs j USING(receipt_id) WHERE e.profile_id=? AND e.occurrence_id=? AND j.state<>'disabled')`

// QueueHistoricalEnrichment scans a bounded keyset outside the writer lock. The deterministic
// receipt links an existing listen as a duplicate, never as a newly accepted ingestion. It
// is the durable checkpoint, including for archive restores which have no ingest receipt.
// Only one occurrence is admitted per call; the worker drains it before scanning further.
// Occurrences are admitted album by album (#85): the scan picks an occurrence in track order, and
// the rest of its album follows before the scan continues. An occurrence without an album, and
// every occurrence of a profile that is not eligible, is admitted on its own as before.
func (s *Sqlite) QueueHistoricalEnrichment(ctx context.Context) (bool, error) {
	if !s.enrichmentHistory.Load() {
		return false, nil
	}
	var available bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_providers WHERE enabled=1 AND available=1 AND (eligibility='configured' OR eligibility='profile-relay' AND EXISTS(SELECT 1 FROM relay_destinations WHERE awaiting_approval=0 AND token<>'' AND url=? AND (pause_class IS NULL OR paused_until<=unixepoch()))))`, enrichtypes.ListenBrainzBase).Scan(&available); err != nil || !available {
		return false, err
	}
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if time.Now().Before(s.historyScanAfter) {
		return false, nil
	}
	profile, occurrence, inAlbum, err := s.nextHistoricalOccurrence(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		s.historyProfile, s.historyOccurrence = 0, 0
		s.historyScanAfter = time.Now().Add(time.Minute)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Covered occurrences are skipped by the read query, so restarting never delays new work
	// by one polling interval for every already completed occurrence.
	receipt := fmt.Sprintf("history:%d:%d", profile, occurrence)
	// album stays zero unless this call admitted an occurrence that has one.
	var album int64
	err = s.withIngestWriter(ctx, func(tx *sql.Conn) error {
		if !s.enrichmentHistory.Load() {
			return nil
		}
		// Recheck under the lock so admission racing with the scan wins without duplicate work.
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_providers WHERE enabled=1 AND available=1 AND (eligibility='configured' OR eligibility='profile-relay' AND EXISTS(SELECT 1 FROM relay_destinations WHERE profile_id=? AND awaiting_approval=0 AND token<>'' AND url=? AND (pause_class IS NULL OR paused_until<=unixepoch()))))`, profile, enrichtypes.ListenBrainzBase).Scan(&eligible); err != nil || !eligible {
			return err
		}
		var covered bool
		if err := tx.QueryRowContext(ctx, historyCovered, profile, occurrence).Scan(&covered); err != nil || covered {
			return err
		}
		var event, title, artist, release string
		var stamp, recording, releaseID int64
		err := tx.QueryRowContext(ctx, `SELECT coalesce(o.release_id,0),l.event_id,l.listened_at,o.recording_id,coalesce(o.presented_title,(SELECT alias FROM track_aliases WHERE track_id=o.id ORDER BY is_primary DESC,alias LIMIT 1),''),
   coalesce((SELECT group_concat(name, ' / ') FROM (SELECT name FROM occurrence_credits WHERE occurrence_id=o.id ORDER BY position)),
   (SELECT group_concat(alias, ' / ') FROM artist_tracks a JOIN artist_aliases n ON n.artist_id=a.artist_id AND n.is_primary=1 WHERE a.track_id=o.id),''),
   coalesce((SELECT alias FROM release_aliases WHERE release_id=o.release_id ORDER BY is_primary DESC,alias LIMIT 1),'')
   FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=? AND l.track_id=? LIMIT 1`, profile, occurrence).Scan(&releaseID, &event, &stamp, &recording, &title, &artist, &release)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		names, err := historyArtistNames(ctx, tx, occurrence)
		if err != nil {
			return err
		}
		snapshot, err := json.Marshal(ingest.Snapshot{Title: title, Artist: artist, ArtistNames: names, Release: release})
		if err != nil {
			return err
		}
		integration := fmt.Sprintf("history:%d", profile)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO integrations(id,profile_id,source_type,display_name,created_at) VALUES(?,?,?,'Listening history',unixepoch())`, integration, profile, historicalSource); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,state,identity_status,resolution_version,event_id,occurrence_id,recording_id,relay_admission_generation)
   VALUES(?,?,?,1,?,'1',?,0,'enrichment',unixepoch(),?,'second','unknown',?,?,'history-v1','duplicate','resolved',1,?,?,?,(SELECT generation FROM relay_destinations WHERE profile_id=? AND awaiting_approval=0 AND url=? AND token<>''))`, receipt, profile, integration, historicalSource, receipt, stamp, string(snapshot), receipt, event, occurrence, recording, profile, enrichtypes.ListenBrainzBase); err != nil {
			return err
		}
		if err := reopenEnrichmentJob(ctx, tx, receipt); err != nil {
			return err
		}
		album = releaseID
		return nil
	})
	switch {
	case err != nil:
	case inAlbum && album == 0:
		// Nothing was admitted, for example because the profile is not eligible: go back to the
		// scan, which visits each occurrence once, instead of walking the album for nothing.
		s.historyAlbum = historyAlbum{}
	case inAlbum:
		s.historyAlbum.after = occurrence
	default:
		s.historyProfile, s.historyOccurrence = profile, occurrence
		if album != 0 {
			// The scan follows track order, so the album has nothing unvisited before this occurrence.
			s.historyAlbum = historyAlbum{profile: profile, release: album, after: occurrence}
		}
	}
	return true, err
}

// StepHistoricalEnrichment is one step of the background history worker and reports whether it
// admitted or worked anything, so that an idle worker can sleep (ISSUE-400). A new occurrence is
// admitted whenever none is waiting, then one receipt is worked, new work before retries, so
// failing lookups never stop the history from advancing (ISSUE-397).
func (s *Sqlite) StepHistoricalEnrichment(ctx context.Context, registry *enrichtypes.Registry) (bool, error) {
	if !s.enrichmentHistory.Load() {
		return false, nil
	}
	if err := s.settleWork(ctx, historyTopic); err != nil {
		return false, err
	}
	var waiting, queued bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_jobs j JOIN ingest_events e USING(receipt_id) WHERE j.state='pending' AND e.source_type='enrichment-history')`).Scan(&waiting); err != nil {
		return false, err
	}
	if !waiting {
		var err error
		if queued, err = s.QueueHistoricalEnrichment(ctx); err != nil {
			return false, err
		}
	}
	resolved, err := s.ResolveNextHistoricalEnrichmentChain(ctx, registry)
	return queued || resolved, err
}

// ResolveNextHistoricalEnrichmentChain shares all fencing and absence rules with live work.
func (s *Sqlite) ResolveNextHistoricalEnrichmentChain(ctx context.Context, registry *enrichtypes.Registry) (bool, error) {
	if !s.enrichmentHistory.Load() {
		return false, nil
	}
	return s.ResolveNextEnrichmentChain(ingest.WithHistoricalEnrichment(ctx), registry)
}

// historyArtistNames returns the artist names of an occurrence for its historical snapshot, each
// name once and in credit order (#85): the album search treats the first name as the main artist,
// so a guest must not come first because of the alphabet. Without credits, the catalog artists of
// the track are used, the primary one first.
func historyArtistNames(ctx context.Context, tx *sql.Conn, occurrence int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM (
 SELECT name, 0 AS secondary, min(position) AS place FROM occurrence_credits WHERE occurrence_id=?1 GROUP BY name
 UNION ALL
 SELECT n.alias, min(a.is_primary=0), min(a.artist_id) FROM artist_tracks a JOIN artist_aliases n ON n.artist_id=a.artist_id AND n.is_primary=1
 WHERE a.track_id=?1 AND NOT EXISTS(SELECT 1 FROM occurrence_credits WHERE occurrence_id=?1) GROUP BY n.alias
 ) ORDER BY secondary, place`, occurrence)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}
