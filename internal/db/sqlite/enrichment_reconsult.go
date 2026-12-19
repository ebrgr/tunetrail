package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/ebrgr/tunetrail/internal/db"
)

// reconsultKey addresses one entity whose user-requested reconsult must reach the external source.
// The memory is process-local on purpose: provider caches live in memory, and the reconsult may be
// remembered the same way (no schema change).
type reconsultKey struct {
	profile int32
	kind    db.EnrichmentAbsenceKind
	id      int64
}

// markReconsulted remembers one entity for the next enrichment pass that can answer it.
func (s *Sqlite) markReconsulted(key reconsultKey) {
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	if s.reconsultEntities == nil {
		s.reconsultEntities = map[reconsultKey]uint64{}
	}
	s.reconsultSequence++
	s.reconsultEntities[key] = s.reconsultSequence
}

// unmarkReconsulted drops the memory when no pass will run for the entity.
func (s *Sqlite) unmarkReconsulted(key reconsultKey) {
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	delete(s.reconsultEntities, key)
}

// claimEntities resolves the occurrence, release and artist entities one pass can answer for the
// claimed listen.
func (s *Sqlite) claimEntities(ctx context.Context, c enrichmentClaim) ([]reconsultKey, error) {
	keys := []reconsultKey{{profile: c.profile, kind: db.EnrichmentAbsenceTrack, id: c.occurrence}}
	var release sql.NullInt64
	var artists string
	err := s.db.QueryRowContext(ctx, `SELECT o.release_id,
		coalesce((SELECT json_group_array(DISTINCT artist_id) FROM (
			SELECT artist_id FROM occurrence_credits WHERE occurrence_id=o.id AND artist_id IS NOT NULL
			UNION SELECT at.artist_id FROM artist_tracks at WHERE at.track_id=o.id)), '[]')
		FROM occurrences o WHERE o.id=?`, c.occurrence).Scan(&release, &artists)
	if errors.Is(err, sql.ErrNoRows) {
		return keys, nil
	}
	if err != nil {
		return nil, err
	}
	if release.Valid {
		keys = append(keys, reconsultKey{profile: c.profile, kind: db.EnrichmentAbsenceRelease, id: release.Int64})
	}
	var ids []int64
	if err := json.Unmarshal([]byte(artists), &ids); err != nil {
		return nil, err
	}
	for _, id := range ids {
		keys = append(keys, reconsultKey{profile: c.profile, kind: db.EnrichmentAbsenceArtist, id: id})
	}
	return keys, nil
}

// reconsultBypassFor reports whether the next lookup of this pass must skip the providers'
// in-memory caches. It is checked right before each external call, so work that started before the
// request but consults after it still reaches the source.
func (s *Sqlite) reconsultBypassFor(ctx context.Context, c enrichmentClaim) (bool, error) {
	s.reconsultMu.Lock()
	empty := len(s.reconsultEntities) == 0
	s.reconsultMu.Unlock()
	if empty {
		return false, nil
	}
	entities, err := s.claimEntities(ctx, c)
	if err != nil {
		return false, err
	}
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	for _, entity := range entities {
		if s.reconsultEntities[entity] != 0 {
			return true, nil
		}
	}
	return false, nil
}

// snapshotReconsult records the pending requests when a pass starts.
func (s *Sqlite) snapshotReconsult(ctx context.Context, c *enrichmentClaim) error {
	keys, err := s.claimEntities(ctx, *c)
	if err != nil {
		return err
	}
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	c.reconsult = make(map[reconsultKey]uint64, len(keys))
	for _, key := range keys {
		c.reconsult[key] = s.reconsultEntities[key]
	}
	return nil
}

// reconsultChanged detects a request made after the pass started; the writer lock serializes its caller with requests.
func (s *Sqlite) reconsultChanged(c enrichmentClaim) bool {
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	for key, version := range c.reconsult {
		if s.reconsultEntities[key] != version {
			return true
		}
	}
	return false
}

// releaseReconsultBypass clears only the requests that the completed pass actually observed.
func (s *Sqlite) releaseReconsultBypass(c enrichmentClaim) {
	s.reconsultMu.Lock()
	defer s.reconsultMu.Unlock()
	for key, version := range c.reconsult {
		if version != 0 && s.reconsultEntities[key] == version {
			delete(s.reconsultEntities, key)
		}
	}
}

// restartReconsult keeps a concurrent request pending and discards recovered provider answers.
func restartReconsult(ctx context.Context, tx *sql.Conn, c enrichmentClaim) error {
	result, err := tx.ExecContext(ctx, `UPDATE enrichment_jobs SET state='pending',lease=NULL,lease_until=NULL,attempts=0 WHERE receipt_id=? AND state='working' AND lease=?`, c.receipt, c.lease)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM enrichment_provider_runs WHERE receipt_id=?`, c.receipt)
	return err
}
