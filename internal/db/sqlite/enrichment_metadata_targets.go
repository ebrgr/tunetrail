package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

// metadataIdentityEvidence captures the per-profile identifier declarations used by a lookup.
func metadataIdentityEvidence(ctx context.Context, q enrichmentReader, c enrichmentClaim) (string, error) {
	var evidence string
	// #85: the album ID declared for the profile is read by lookups too, so it is fenced with the rest.
	err := q.QueryRowContext(ctx, `SELECT coalesce(json_group_array(json_array(recording_id,artist_id,value,source,instance)), '[]') FROM (
 SELECT recording_id,artist_id,value,source,instance FROM metadata_values
 WHERE profile_id=? AND kind='mbid' AND recording_id=?
 UNION ALL
 SELECT NULL,NULL,value,source,instance FROM metadata_values
 WHERE profile_id=? AND kind='mbid' AND release_id=(SELECT release_id FROM occurrences WHERE id=?)
 UNION ALL
 SELECT recording_id,artist_id,value,source,instance FROM metadata_values
 WHERE profile_id=? AND kind='mbid' AND artist_id IN (
 SELECT artist_id FROM occurrence_credits WHERE occurrence_id=? AND artist_id IS NOT NULL
 UNION SELECT artist_id FROM artist_tracks WHERE track_id=?)
 ORDER BY recording_id,artist_id,value,source,instance)`, c.profile, c.recording, c.profile, c.occurrence, c.profile, c.occurrence, c.occurrence).Scan(&evidence)
	return evidence, err
}

// metadataLookupKey stores the MBID for a single queried entity.
func metadataLookupKey(target enrichtypes.MetadataTarget) ([]byte, error) {
	id, err := uuid.Parse(target.MBID)
	if err != nil || id == uuid.Nil {
		return nil, fmt.Errorf("invalid metadata MBID")
	}
	return id[:], nil
}

// knownRelease returns the album of the receipt's occurrence and the album ID a lookup may rely on
// (#85): the shared catalog's, else the one the listen carried, else the single ID declared for
// this profile. Two different declared IDs are a conflict, and then none is used.
func (s *Sqlite) knownRelease(ctx context.Context, c enrichmentClaim, snap ingest.Snapshot) (sql.NullInt64, uuid.UUID, error) {
	var release sql.NullInt64
	var catalog, declared sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT o.release_id,r.musicbrainz_id,(SELECT min(value) FROM metadata_values
 WHERE profile_id=? AND release_id=o.release_id AND kind='mbid' HAVING count(DISTINCT value)=1)
 FROM occurrences o LEFT JOIN releases r ON r.id=o.release_id WHERE o.id=?`, c.profile, c.occurrence).Scan(&release, &catalog, &declared)
	if err != nil {
		return release, uuid.Nil, err
	}
	for _, candidate := range []string{catalog.String, snap.ReleaseMBID, snap.MappedReleaseMBID, declared.String} {
		if id := uuidFromSnapshot(candidate); id != uuid.Nil {
			return release, id, nil
		}
	}
	return release, uuid.Nil, nil
}

// metadataTargets selects only bound entities that this source has not answered conclusively. The
// album ID comes from knownRelease, so an ID declared for the profile is looked up as well (#85).
func (s *Sqlite) metadataTargets(ctx context.Context, c enrichmentClaim, snap ingest.Snapshot, prior []enrichtypes.Declaration, source, instance string) ([]enrichtypes.MetadataTarget, error) {
	instance = enrichtypes.InstanceKey(instance)
	var targets []enrichtypes.MetadataTarget
	seen := map[string]bool{}
	uniquePrior := func(entity, name string) uuid.UUID {
		var found uuid.UUID
		for _, d := range prior {
			if d.Entity != entity || d.Field != "musicbrainz_id" || (entity == "artist" && !strings.EqualFold(d.Name, name)) {
				continue
			}
			id := uuidFromSnapshot(d.Value)
			if id == uuid.Nil {
				continue
			}
			if found != uuid.Nil && found != id {
				return uuid.Nil
			}
			found = id
		}
		return found
	}
	add := func(entity, name string, entityID int64, mbid string) error {
		id, err := uuid.Parse(mbid)
		if err != nil || id == uuid.Nil || entityID == 0 {
			return nil
		}
		column := map[string]string{"recording": "occurrence_id", "release": "release_id", "release-group": "release_id", "artist": "artist_id"}[entity]
		if column == "" {
			return fmt.Errorf("unknown metadata entity %q", entity)
		}
		target := enrichtypes.MetadataTarget{Entity: entity, Name: name, MBID: id.String()}
		if entity == "release" {
			if group := uuidFromSnapshot(snap.ReleaseGroupMBID); group != uuid.Nil {
				target.GroupMBID = group.String()
			}
		}
		key, err := metadataLookupKey(target)
		if err != nil {
			return err
		}
		if entity == "release" || entity == "release-group" {
			// Missing identifiers do not contradict a previous answer for this release.
			var oldRelease, oldGroup []byte
			err := s.db.QueryRowContext(ctx, `SELECT a.mbid,a.group_mbid FROM enrichment_absences a JOIN metadata_sources s ON s.id=a.source_id WHERE a.profile_id=? AND a.release_id=? AND s.source=? AND instance_key(s.instance)=? AND (a.partial=0 OR EXISTS(SELECT 1 FROM descriptive_metadata m WHERE m.profile_id=a.profile_id AND m.source_id=a.source_id AND m.release_id=a.release_id))`, c.profile, entityID, source, instance).Scan(&oldRelease, &oldGroup)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil {
				var release, group []byte
				if entity == "release-group" {
					group = key
				} else {
					release = key
					if target.GroupMBID != "" {
						parsed, err := uuid.Parse(target.GroupMBID)
						if err != nil {
							return err
						}
						group = parsed[:]
					}
				}
				changed := (release != nil && !bytes.Equal(release, oldRelease)) || (group != nil && !bytes.Equal(group, oldGroup))
				if !changed {
					return nil
				}
				targets = append(targets, target)
				return nil
			}
		}
		var complete bool
		kindFilter := ""
		if entity == "release" {
			kindFilter = ` AND m.kind<>'first_release_date'`
		} else if entity == "release-group" {
			kindFilter = ` AND m.kind='first_release_date'`
		}
		markerActive := ` AND (a.partial=0 OR EXISTS(SELECT 1 FROM descriptive_metadata v WHERE v.profile_id=a.profile_id AND v.source_id=a.source_id AND v.` + column + `=a.` + column + `))`
		query := `SELECT EXISTS(SELECT 1 FROM metadata_sources s WHERE s.source=? AND instance_key(s.instance)=? AND (
 (EXISTS(SELECT 1 FROM descriptive_metadata m WHERE m.profile_id=? AND m.source_id=s.id AND m.` + column + `=?` + kindFilter + `)
 AND NOT EXISTS(SELECT 1 FROM enrichment_absences a WHERE a.profile_id=? AND a.source_id=s.id AND a.` + column + `=? AND a.mbid IS NOT ?` + markerActive + `)) OR
 EXISTS(SELECT 1 FROM enrichment_absences a WHERE a.profile_id=? AND a.source_id=s.id AND a.` + column + `=? AND a.mbid=?` + markerActive + `)))`
		if err := s.db.QueryRowContext(ctx, query, source, instance, c.profile, entityID, c.profile, entityID, key, c.profile, entityID, key).Scan(&complete); err != nil {
			return err
		}
		if !complete {
			key := fmt.Sprintf("%s:%d:%s", entity, entityID, id.String())
			if !seen[key] {
				targets = append(targets, target)
				seen[key] = true
			}
		}
		return nil
	}
	recording := uuidFromSnapshot(snap.Recording, snap.MappedRecording)
	if recording == uuid.Nil {
		recording = uniquePrior("recording", "")
	}
	if err := add("recording", "", c.occurrence, recording.String()); err != nil {
		return nil, err
	}
	releaseID, releaseMBID, err := s.knownRelease(ctx, c, snap)
	if err != nil {
		return nil, err
	}
	if releaseID.Valid {
		entity, id := "release", releaseMBID.String()
		if releaseMBID == uuid.Nil {
			entity, id = "release-group", snap.ReleaseGroupMBID
		}
		if err := add(entity, "", releaseID.Int64, id); err != nil {
			return nil, err
		}
	}
	for i, name := range snap.ArtistCreditNames() {
		entityID := c.artists[name]
		if entityID == 0 {
			continue
		}
		var stored sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT musicbrainz_id FROM artists WHERE id=?`, entityID).Scan(&stored); err != nil {
			return nil, err
		}
		id := uuidFromSnapshot(stored.String)
		for _, mapping := range snap.ArtistMbidMappings {
			if id == uuid.Nil && strings.EqualFold(mapping.Name, name) {
				id = uuidFromSnapshot(mapping.MBID)
			}
		}
		if id == uuid.Nil && len(snap.ArtistMBIDs) == len(snap.ArtistCreditNames()) {
			id = uuidFromSnapshot(snap.ArtistMBIDs[i])
		}
		if id == uuid.Nil && len(snap.MappedArtistMBIDs) == len(snap.ArtistCreditNames()) {
			id = uuidFromSnapshot(snap.MappedArtistMBIDs[i])
		}
		if id == uuid.Nil {
			id = uniquePrior("artist", name)
		}
		if err := add("artist", name, entityID, id.String()); err != nil {
			return nil, err
		}
	}
	return targets, nil
}

// storeEnrichmentAbsence stores a source-specific empty answer for one bound entity.
func storeEnrichmentAbsence(ctx context.Context, tx *sql.Conn, c enrichmentClaim, source, instance string, target enrichtypes.MetadataTarget, withMBID bool) error {
	if source == "" || instance == "" {
		return nil
	}
	// The instance is stored as the caller passes it (the credential-free key for MusicBrainz, the
	// service's own value otherwise); comparisons use the key, which also matches legacy rows
	// recorded with the raw URL (ISSUE-226).
	key := enrichtypes.InstanceKey(instance)
	var mbid, group any
	if withMBID {
		key, err := metadataLookupKey(target)
		if err != nil {
			return err
		}
		if target.Entity == "release-group" {
			group = key
		} else {
			mbid = key
			if target.Entity == "release" && target.GroupMBID != "" {
				id, err := uuid.Parse(target.GroupMBID)
				if err != nil || id == uuid.Nil {
					return fmt.Errorf("invalid release group MBID")
				}
				group = id[:]
			}
		}
	}
	var column string
	var entityID int64
	switch target.Entity {
	case "recording":
		column, entityID = "occurrence_id", c.occurrence
	case "artist":
		column, entityID = "artist_id", c.artists[target.Name]
	case "release", "release-group":
		column = "release_id"
		var id sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT release_id FROM occurrences WHERE id=?`, c.occurrence).Scan(&id); err != nil {
			return err
		}
		entityID = id.Int64
	default:
		return nil
	}
	if entityID == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES(?,?)`, source, instance); err != nil {
		return err
	}
	// A partial marker remains effective only while this instance's values still exist.
	var partial bool
	valueScope := `m.` + column + `=?`
	if target.Entity == "recording" && !withMBID {
		// Navidrome answers cover both the occurrence and its release in one lookup.
		valueScope = `(m.occurrence_id=? OR m.release_id=(SELECT release_id FROM occurrences WHERE id=?))`
	}
	args := []any{c.profile, entityID}
	if target.Entity == "recording" && !withMBID {
		args = append(args, entityID)
	}
	args = append(args, source, key)
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND `+valueScope+` AND s.source=? AND instance_key(s.instance)=?)`, args...).Scan(&partial); err != nil {
		return err
	}
	if target.Entity == "release" || target.Entity == "release-group" {
		// Retain identifiers omitted by this listen while updating identifiers it supplied.
		res, err := tx.ExecContext(ctx, `UPDATE enrichment_absences SET mbid=coalesce(?,mbid),group_mbid=coalesce(?,group_mbid),partial=? WHERE profile_id=? AND release_id=? AND source_id IN (SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=?)`, mbid, group, partial, c.profile, entityID, source, key)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO enrichment_absences(profile_id,source_id,release_id,mbid,group_mbid,partial) SELECT ?,(SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=? ORDER BY (instance=?) DESC, id LIMIT 1),?,?,?,?`, c.profile, source, key, key, entityID, mbid, group, partial)
		return err
	}
	// Replace the old MBID-specific answer atomically when the identifier changes.
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO enrichment_absences(profile_id,source_id,`+column+`,mbid,partial) SELECT ?,(SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=? ORDER BY (instance=?) DESC, id LIMIT 1),?,?,?`, c.profile, source, key, key, entityID, mbid, partial) //nolint:gosec // column is a constant chosen by the switch
	return err
}

// retainReleaseAbsence preserves an existing marker when a different release identifier succeeds.
func retainReleaseAbsence(ctx context.Context, tx *sql.Conn, c enrichmentClaim, source, instance string, target enrichtypes.MetadataTarget) (bool, error) {
	instance = enrichtypes.InstanceKey(instance)
	if target.Entity != "release" && target.Entity != "release-group" {
		return false, nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrichment_absences a JOIN metadata_sources s ON s.id=a.source_id JOIN occurrences o ON o.release_id=a.release_id WHERE a.profile_id=? AND o.id=? AND s.source=? AND instance_key(s.instance)=?)`, c.profile, c.occurrence, source, instance).Scan(&exists)
	if err != nil || !exists {
		return false, err
	}
	return true, storeEnrichmentAbsence(ctx, tx, c, source, instance, target, true)
}

// clearEnrichmentAbsence removes an obsolete negative answer after a successful replacement.
func clearEnrichmentAbsence(ctx context.Context, tx *sql.Conn, c enrichmentClaim, source, instance string, target enrichtypes.MetadataTarget) error {
	instance = enrichtypes.InstanceKey(instance)
	var column string
	var id int64
	switch target.Entity {
	case "recording":
		column, id = "occurrence_id", c.occurrence
	case "artist":
		column, id = "artist_id", c.artists[target.Name]
	case "release", "release-group":
		column = "release_id"
		var release sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT release_id FROM occurrences WHERE id=?`, c.occurrence).Scan(&release); err != nil {
			return err
		}
		id = release.Int64
	default:
		return nil
	}
	if id == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM enrichment_absences WHERE profile_id=? AND `+column+`=? AND source_id IN (SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=?)`, c.profile, id, source, instance) //nolint:gosec // column is a constant chosen by the switch
	return err
}

// metadataAnswerHasNoStoredValues recognizes a complete answer excluded by source-wide limits.
func metadataAnswerHasNoStoredValues(ctx context.Context, tx *sql.Conn, c enrichmentClaim, source, instance string, target enrichtypes.MetadataTarget) (bool, error) {
	instance = enrichtypes.InstanceKey(instance)
	var column, filter string
	var id int64
	switch target.Entity {
	case "recording":
		column, id = "occurrence_id", c.occurrence
	case "artist":
		column, id = "artist_id", c.artists[target.Name]
	case "release", "release-group":
		column = "release_id"
		if target.Entity == "release" {
			filter = ` AND m.kind<>'first_release_date'`
		} else {
			filter = ` AND m.kind='first_release_date'`
		}
		var release sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT release_id FROM occurrences WHERE id=?`, c.occurrence).Scan(&release); err != nil {
			return false, err
		}
		id = release.Int64
	default:
		return true, nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND m.`+column+`=? AND s.source=? AND instance_key(s.instance)=?`+filter+`)`, c.profile, id, source, instance).Scan(&exists)
	return !exists, err
}
