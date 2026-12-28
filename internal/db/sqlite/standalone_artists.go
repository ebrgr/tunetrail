package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
)

// standaloneArtistVisible fences identities whose primary aliases belong to an owner import.
// The arguments are internal SQL expressions, never request text.
func standaloneArtistVisible(artist, profile string) string {
	return `(NOT EXISTS (SELECT 1 FROM artist_aliases v WHERE v.artist_id=` + artist + ` AND v.is_primary=1 AND v.source LIKE 'ProfileImport:%')
 OR EXISTS (SELECT 1 FROM artist_aliases v WHERE v.artist_id=` + artist + ` AND v.is_primary=1 AND (v.source NOT LIKE 'ProfileImport:%' OR v.source='ProfileImport:'||` + profile + `)))`
}

// standaloneArtistCandidates uses exact eligible aliases; imported secondary aliases stay display-only.
func standaloneArtistCandidates(name, profile string) string {
	return `SELECT a.artist_id FROM artist_aliases a WHERE a.alias=` + name + ` COLLATE BINARY
 AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%')
 AND (a.source NOT LIKE 'ProfileImport:%' OR a.source='ProfileImport:'||` + profile + `)
 AND ` + standaloneArtistVisible("a.artist_id", profile)
}

// standaloneArtist resolves one name on the caller's transaction, optionally creating it.
// Ambiguous names remain unlinked even when creation is requested.
func standaloneArtist(ctx context.Context, tx bridgedTrackWriter, profile int32, name, source, image string, create bool) (int64, error) {
	var id int64
	var matches int
	err := tx.QueryRowContext(ctx, `SELECT coalesce(min(artist_id),0),count(DISTINCT artist_id) FROM (`+standaloneArtistCandidates("?", "?")+`)`, name, profile, profile).Scan(&id, &matches)
	if err != nil {
		return 0, fmt.Errorf("resolve standalone artist: %w", err)
	}
	if matches > 1 {
		return 0, nil
	}
	if matches == 0 && create {
		if err := tx.QueryRowContext(ctx, `INSERT INTO artists(image,image_source) VALUES(?,nullif(?,'')) RETURNING id`, nativeImageID(image), image).Scan(&id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO artist_aliases VALUES(?,?,?,1)`, id, name, source); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// GetUnlinkedOccurrenceCredits returns exact slots for the standalone editor only.
func (s *Sqlite) GetUnlinkedOccurrenceCredits(ctx context.Context, occurrence int32) ([]db.OccurrenceCredit, error) {
	if err := s.requireRelated(ctx, "track", occurrence); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.position,c.name FROM occurrence_credits c JOIN occurrences o ON o.id=c.occurrence_id
 WHERE c.occurrence_id=? AND o.release_id IS NULL AND c.artist_id IS NULL ORDER BY c.position`, occurrence)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var credits []db.OccurrenceCredit
	for rows.Next() {
		var c db.OccurrenceCredit
		if err := rows.Scan(&c.Position, &c.Name); err != nil {
			return nil, err
		}
		credits = append(credits, c)
	}
	return credits, rows.Err()
}

// LinkOccurrenceCredit atomically checks the original slot, name and profile visibility.
// A shared credit cannot expose an owner's imported identity to another listening profile.
func (s *Sqlite) LinkOccurrenceCredit(ctx context.Context, occurrence int32, position int, name string, artist int32) error {
	if occurrence <= 0 || position < 0 || name == "" || artist <= 0 {
		return db.ErrInvalidInput
	}
	//nolint:gosec // the condition is built from constants
	result, err := s.db.ExecContext(ctx, `UPDATE occurrence_credits AS c SET artist_id=?
 WHERE c.occurrence_id=? AND c.position=? AND c.name=? COLLATE BINARY AND c.artist_id IS NULL
 AND EXISTS (SELECT 1 FROM occurrences o WHERE o.id=c.occurrence_id AND o.release_id IS NULL)
 AND (?<=0 OR EXISTS (SELECT 1 FROM listens l WHERE l.track_id=c.occurrence_id AND l.profile_id=?))
 AND EXISTS (SELECT 1 FROM artists WHERE id=?)
 AND NOT EXISTS (SELECT 1 FROM (SELECT DISTINCT profile_id FROM listens WHERE track_id=c.occurrence_id) l WHERE NOT `+standaloneArtistVisible("?", "l.profile_id")+`)`,
		artist, occurrence, position, name, db.ProfileID(ctx), db.ProfileID(ctx), artist, artist, artist)
	if err != nil {
		return fmt.Errorf("link occurrence credit: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return db.ErrConflict
	}
	return nil
}

// mergedStandaloneCredits is shared by the mutation and its impact preview.
// Source aliases still exist here; excluding that artist models the post-merge catalog.
func mergedStandaloneCredits() string {
	return `SELECT c.occurrence_id,c.position FROM occurrence_credits c
 WHERE c.artist_id IS NULL AND c.name COLLATE BINARY IN (
 SELECT a.alias FROM artist_aliases a JOIN artist_aliases b ON b.alias=a.alias COLLATE BINARY WHERE a.artist_id=? AND b.artist_id=?)
 AND EXISTS (SELECT 1 FROM occurrences o WHERE o.id=c.occurrence_id AND o.release_id IS NULL)
 AND EXISTS (SELECT 1 FROM listens l WHERE l.track_id=c.occurrence_id)
 AND NOT EXISTS (SELECT 1 FROM (SELECT DISTINCT profile_id FROM listens WHERE track_id=c.occurrence_id) l WHERE coalesce((
 SELECT min(artist_id) FROM (` + standaloneArtistCandidates("c.name", "l.profile_id") + `) WHERE artist_id<>? HAVING count(DISTINCT artist_id)=1),0)<>?)`
}

// relinkMergedStandaloneCredits links only names that the merge made unique.
// Every listening profile must independently resolve the exact name to the destination.
func relinkMergedStandaloneCredits(ctx context.Context, tx *sql.Tx, from, to int32) error {
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='occurrence_credits')`).Scan(&available); err != nil || !available {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE occurrence_credits SET artist_id=? WHERE (occurrence_id,position) IN (`+mergedStandaloneCredits()+`)`, to, from, to, from, to) //nolint:gosec // the subquery is built from constants
	return err
}

// createUnknownStandaloneCredits also handles an accepted reuse of an old unresolved occurrence.
// Known or ambiguous names are left for the explicit editor or an artist merge.
func createUnknownStandaloneCredits(ctx context.Context, tx *sql.Conn, occurrence int64, proof occurrenceProof, images map[string]string) error {
	//nolint:gosec // the subquery is built from constants
	rows, err := tx.QueryContext(ctx, `SELECT c.position,c.name FROM occurrence_credits c WHERE c.occurrence_id=? AND c.artist_id IS NULL
 AND NOT EXISTS (`+standaloneArtistCandidates("c.name", "?")+`)`, occurrence, proof.profile, proof.profile)
	if err != nil {
		return err
	}
	var credits []db.OccurrenceCredit
	for rows.Next() {
		var c db.OccurrenceCredit
		if err := rows.Scan(&c.Position, &c.Name); err != nil {
			rows.Close()
			return err
		}
		credits = append(credits, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, c := range credits {
		if proof.artists[c.Name] != 0 {
			continue
		}
		artist, err := standaloneArtist(ctx, tx, proof.profile, c.Name, proof.aliasSource, images[c.Name], true)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE occurrence_credits SET artist_id=nullif(?,0) WHERE occurrence_id=? AND position=? AND artist_id IS NULL`, artist, occurrence, c.Position); err != nil {
			return err
		}
	}
	return nil
}
