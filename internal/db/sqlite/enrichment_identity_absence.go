package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"github.com/ebrgr/tunetrail/internal/ingest"
)

// identityFingerprint binds a negative answer to the corrected query and catalog evidence, without credentials or timestamps.
func identityFingerprint(c enrichmentClaim, req enrichtypes.Request, provider string) ([]byte, error) {
	s := req.Snapshot
	snapshot := ingest.Snapshot{Title: s.Title, Artist: s.Artist, Release: s.Release, DurationMS: s.DurationMS, DiscNumber: s.DiscNumber, TrackNumber: s.TrackNumber, TruncatedFields: s.TruncatedFields, Recording: s.Recording, MappedRecording: s.MappedRecording, ReleaseMBID: s.ReleaseMBID, MappedReleaseMBID: s.MappedReleaseMBID, ArtistNames: s.ArtistNames, ArtistMBIDs: s.ArtistMBIDs, MappedArtistMBIDs: s.MappedArtistMBIDs, ArtistMbidMappings: s.ArtistMbidMappings}
	// Omit snapshot and catalog fields that these providers never inspect.
	catalog := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(c.catalog), &catalog); err != nil {
		return nil, err
	}
	switch provider {
	case enrichtypes.SubsonicDescriptor.ID:
		snapshot.ReleaseMBID, snapshot.MappedReleaseMBID = "", ""
		delete(catalog, "release_mbid")
	case enrichtypes.MusicBrainzDescriptor.ID:
		snapshot.DiscNumber, snapshot.TrackNumber = 0, 0
		snapshot.ReleaseMBID, snapshot.MappedReleaseMBID = "", ""
		delete(catalog, "disc")
		delete(catalog, "track")
		delete(catalog, "release_mbid")
	case enrichtypes.ListenBrainzDescriptor.ID:
		snapshot.DurationMS, snapshot.DiscNumber, snapshot.TrackNumber = 0, 0, 0
		delete(catalog, "duration")
		delete(catalog, "disc")
		delete(catalog, "track")
	}
	type prior struct{ Entity, Name, Field, Value, Source string }
	declarations := make([]prior, 0, len(req.Prior))
	for _, d := range req.Prior {
		if provider == enrichtypes.SubsonicDescriptor.ID && d.Field == "isrc" {
			continue
		}
		declarations = append(declarations, prior{d.Entity, d.Name, d.Field, d.Value, d.Source})
	}
	data, err := json.Marshal(struct {
		Snapshot  ingest.Snapshot
		Prior     []prior
		Recording bool
		Artists   []string
		Catalog   map[string]json.RawMessage
	}{snapshot, declarations, req.Recording, req.Artists, catalog})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

// identityMarked checks only the matching profile, source instance and current evidence.
func (s *Sqlite) identityMarked(ctx context.Context, c enrichmentClaim, source, instance string, fingerprint []byte) (bool, error) {
	var marked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identity_absences a JOIN metadata_sources s ON s.id=a.source_id WHERE a.profile_id=? AND a.occurrence_id=? AND s.source=? AND instance_key(s.instance)=? AND a.fingerprint_version=1 AND a.fingerprint=?)`, c.profile, c.occurrence, source, enrichtypes.InstanceKey(instance), fingerprint).Scan(&marked)
	return marked, err
}

// writeIdentityAbsence replaces a stale mark only after the lookup has passed its transaction fences.
func writeIdentityAbsence(ctx context.Context, tx *sql.Conn, c enrichmentClaim, source, instance string, fingerprint []byte, absent bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM identity_absences WHERE profile_id=? AND occurrence_id=? AND source_id IN (SELECT id FROM metadata_sources WHERE source=? AND instance_key(instance)=?)`, c.profile, c.occurrence, source, enrichtypes.InstanceKey(instance)); err != nil {
		return err
	}
	if !absent {
		return nil
	}
	// New source rows use a credential-free instance key; existing rows keep their established format.
	key := enrichtypes.InstanceKey(instance)
	if _, err := tx.ExecContext(ctx, `INSERT INTO metadata_sources(source,instance) SELECT ?,? WHERE NOT EXISTS (SELECT 1 FROM metadata_sources WHERE source=? AND instance_key(instance)=?)`, source, key, source, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO identity_absences(profile_id,source_id,occurrence_id,fingerprint,fingerprint_version) SELECT ?,id,?,?,1 FROM metadata_sources WHERE source=? AND instance_key(instance)=? ORDER BY id LIMIT 1`, c.profile, c.occurrence, fingerprint, source, key)
	return err
}

// identityLookupEvidence fences catalog declarations that can change while a service is consulted.
func identityLookupEvidence(ctx context.Context, q enrichmentReader, c enrichmentClaim) (string, error) {
	ids, err := metadataIdentityEvidence(ctx, q, c)
	if err != nil {
		return "", err
	}
	var isrc string
	err = q.QueryRowContext(ctx, `SELECT coalesce(json_group_array(json_array(value,source_id)), '[]') FROM (SELECT value,source_id FROM descriptive_metadata WHERE profile_id=? AND occurrence_id=? AND kind='isrc' ORDER BY value,source_id)`, c.profile, c.occurrence).Scan(&isrc)
	if err != nil {
		return "", err
	}
	return ids + "\n" + isrc, nil
}
