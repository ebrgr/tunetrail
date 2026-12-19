package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
)

// repairLegacyMusicBrainzInstances rewrites, at startup, the MusicBrainz instance columns that
// earlier versions recorded with the raw configured URL (possibly with an embedded credential) to
// the credential-free key, merging rows that coincide after the swap (ISSUE-226, option A).
//
// It runs inside the configuration transaction, is idempotent (a second run changes nothing) and
// never touches Navidrome or ListenBrainz rows. Only rows that become exact duplicates of another
// after the swap are deleted; values, retry marks and no-data marks are repointed or merged onto
// the surviving source row before the duplicated one is dropped, so no value or mark is lost.
// When two marks for the same entity carry different MBIDs, the surviving row keeps its MBID and
// the catalog change triggers a reconsult, the same conservative path the reader already uses.
func repairLegacyMusicBrainzInstances(ctx context.Context, tx *sql.Conn) (bool, error) {
	// secure_delete zeroes the pages this pass frees, so the credential text is not left in free
	// pages by the repair itself. Pages freed by earlier runs are only reclaimed by VACUUM.
	if _, err := tx.ExecContext(ctx, "PRAGMA secure_delete=ON"); err != nil {
		return false, err
	}
	defer func() { _, _ = tx.ExecContext(ctx, "PRAGMA secure_delete=OFF") }()

	changed := false
	if ok, err := repairMusicBrainzSources(ctx, tx); err != nil {
		return false, err
	} else {
		changed = ok || changed
	}
	if ok, err := repairMusicBrainzValues(ctx, tx); err != nil {
		return false, err
	} else {
		changed = ok || changed
	}
	res, err := tx.ExecContext(ctx, `UPDATE enrichment_provider_runs SET instance=instance_key(instance)
		WHERE provider=? AND instance IS NOT NULL AND instance_key(instance)<>instance`, enrichtypes.MusicBrainzDescriptor.ID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else {
		changed = changed || n > 0
	}
	// A job carries the first recorded instance of the chain; Navidrome hashes and ListenBrainz
	// keeps its fixed base URL, so any other URL-shaped value is a legacy MusicBrainz endpoint.
	res, err = tx.ExecContext(ctx, `UPDATE enrichment_jobs SET instance=instance_key(instance)
		WHERE instance IS NOT NULL AND instance_key(instance)<>instance AND instance<>?`, enrichtypes.ListenBrainzBase)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else {
		changed = changed || n > 0
	}
	return changed, nil
}

// repairMusicBrainzSources unites metadata_sources rows that coincide under the key and repoints
// their descriptive values, retry marks and no-data marks onto the surviving row first.
func repairMusicBrainzSources(ctx context.Context, tx *sql.Conn) (bool, error) {
	type sourceRow struct {
		id       int64
		instance string
	}
	var rows []sourceRow
	queryRows, err := tx.QueryContext(ctx, `SELECT id,instance FROM metadata_sources
		WHERE source=? AND instance_key(instance)<>instance ORDER BY id`, enrichtypes.MusicBrainzDescriptor.Source)
	if err != nil {
		return false, err
	}
	for queryRows.Next() {
		var row sourceRow
		if err := queryRows.Scan(&row.id, &row.instance); err != nil {
			queryRows.Close()
			return false, err
		}
		rows = append(rows, row)
	}
	if err := queryRows.Err(); err != nil {
		queryRows.Close()
		return false, err
	}
	queryRows.Close()

	changed := false
	for _, row := range rows {
		key := enrichtypes.InstanceKey(row.instance)
		var survivor int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM metadata_sources
			WHERE source=? AND instance_key(instance)=? ORDER BY (instance=?) DESC, id LIMIT 1`,
			enrichtypes.MusicBrainzDescriptor.Source, key, key).Scan(&survivor)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return false, err
		}
		if survivor == row.id {
			if _, err := tx.ExecContext(ctx, `UPDATE metadata_sources SET instance=? WHERE id=?`, key, row.id); err != nil {
				return false, err
			}
			changed = true
			continue
		}
		if err := mergeMusicBrainzSource(ctx, tx, row.id, survivor); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// mergeMusicBrainzSource folds the doomed source row into the survivor and drops only rows that
// become exact duplicates, after every dependent was repointed or merged.
func mergeMusicBrainzSource(ctx context.Context, tx *sql.Conn, doomed, survivor int64) error {
	// Descriptive values: exact duplicates of a survivor row are dropped, the rest are repointed.
	type descriptiveRow struct {
		id, profile, artist, occurrence, release int64
		kind, value                              string
	}
	var descriptive []descriptiveRow
	queryRows, err := tx.QueryContext(ctx, `SELECT id,profile_id,coalesce(artist_id,0),coalesce(occurrence_id,0),coalesce(release_id,0),kind,value
		FROM descriptive_metadata WHERE source_id=?`, doomed)
	if err != nil {
		return err
	}
	for queryRows.Next() {
		var row descriptiveRow
		if err := queryRows.Scan(&row.id, &row.profile, &row.artist, &row.occurrence, &row.release, &row.kind, &row.value); err != nil {
			queryRows.Close()
			return err
		}
		descriptive = append(descriptive, row)
	}
	if err := queryRows.Err(); err != nil {
		queryRows.Close()
		return err
	}
	queryRows.Close()
	for _, row := range descriptive {
		var duplicate int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM descriptive_metadata WHERE profile_id=? AND source_id=? AND kind=? AND value=?
			AND coalesce(artist_id,0)=? AND coalesce(occurrence_id,0)=? AND coalesce(release_id,0)=? LIMIT 1`,
			row.profile, survivor, row.kind, row.value, row.artist, row.occurrence, row.release).Scan(&duplicate)
		if err == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM descriptive_metadata WHERE id=?`, row.id); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE descriptive_metadata SET source_id=? WHERE id=?`, survivor, row.id); err != nil {
			return err
		}
	}

	// Retry marks: a mark the survivor already covers is a duplicate, the rest are repointed.
	type retryRow struct {
		profile, occurrence int64
	}
	var retries []retryRow
	queryRows, err = tx.QueryContext(ctx, `SELECT profile_id,occurrence_id FROM metadata_retries WHERE source_id=?`, doomed)
	if err != nil {
		return err
	}
	for queryRows.Next() {
		var row retryRow
		if err := queryRows.Scan(&row.profile, &row.occurrence); err != nil {
			queryRows.Close()
			return err
		}
		retries = append(retries, row)
	}
	if err := queryRows.Err(); err != nil {
		queryRows.Close()
		return err
	}
	queryRows.Close()
	for _, row := range retries {
		var duplicate int64
		err := tx.QueryRowContext(ctx, `SELECT source_id FROM metadata_retries WHERE profile_id=? AND occurrence_id=? AND source_id=? LIMIT 1`,
			row.profile, row.occurrence, survivor).Scan(&duplicate)
		if err == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM metadata_retries WHERE profile_id=? AND occurrence_id=? AND source_id=?`,
				row.profile, row.occurrence, doomed); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE metadata_retries SET source_id=? WHERE profile_id=? AND occurrence_id=? AND source_id=?`,
			survivor, row.profile, row.occurrence, doomed); err != nil {
			return err
		}
	}

	// No-data marks: merge onto the survivor (definitive partial wins, MBIDs are kept), make the
	// merged row an exact duplicate of the survivor and drop it; distinct entities are repointed.
	type absenceRow struct {
		id, profile, occurrence, release, artist int64
		partial                                  int
		mbid, group                              []byte
	}
	var absences []absenceRow
	queryRows, err = tx.QueryContext(ctx, `SELECT id,profile_id,coalesce(occurrence_id,0),coalesce(release_id,0),coalesce(artist_id,0),partial,mbid,group_mbid
		FROM enrichment_absences WHERE source_id=?`, doomed)
	if err != nil {
		return err
	}
	for queryRows.Next() {
		var row absenceRow
		if err := queryRows.Scan(&row.id, &row.profile, &row.occurrence, &row.release, &row.artist, &row.partial, &row.mbid, &row.group); err != nil {
			queryRows.Close()
			return err
		}
		absences = append(absences, row)
	}
	if err := queryRows.Err(); err != nil {
		queryRows.Close()
		return err
	}
	queryRows.Close()
	for _, row := range absences {
		var existing absenceRow
		err := tx.QueryRowContext(ctx, `SELECT id,partial,mbid,group_mbid FROM enrichment_absences WHERE profile_id=? AND source_id=?
			AND coalesce(occurrence_id,0)=? AND coalesce(release_id,0)=? AND coalesce(artist_id,0)=? LIMIT 1`,
			row.profile, survivor, row.occurrence, row.release, row.artist).Scan(&existing.id, &existing.partial, &existing.mbid, &existing.group)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, `UPDATE enrichment_absences SET source_id=? WHERE id=?`, survivor, row.id); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		partial := existing.partial
		if row.partial == 0 {
			partial = 0
		}
		mbid := existing.mbid
		if mbid == nil {
			mbid = row.mbid
		}
		group := existing.group
		if group == nil {
			group = row.group
		}
		if _, err := tx.ExecContext(ctx, `UPDATE enrichment_absences SET partial=?,mbid=?,group_mbid=? WHERE id=?`,
			partial, mbid, group, existing.id); err != nil {
			return err
		}
		// The merged row is now an exact duplicate of the survivor.
		if _, err := tx.ExecContext(ctx, `UPDATE enrichment_absences SET partial=?,mbid=?,group_mbid=? WHERE id=?`,
			partial, mbid, group, row.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM enrichment_absences WHERE id=?`, row.id); err != nil {
			return err
		}
	}

	// Every dependent was repointed or dropped, so the duplicated source row can go.
	if _, err := tx.ExecContext(ctx, `DELETE FROM metadata_sources WHERE id=?`, doomed); err != nil {
		return err
	}
	return nil
}

// repairMusicBrainzValues rewrites metadata_values.instance to the key, uniting rows that would
// coincide under the unique indexes: the surviving row keeps the earliest observation.
func repairMusicBrainzValues(ctx context.Context, tx *sql.Conn) (bool, error) {
	type valueRow struct {
		id, profile, artist, recording, release, occurrence int64
		eventID, kind, instance, value, source, observedAt  string
	}
	var rows []valueRow
	queryRows, err := tx.QueryContext(ctx, `SELECT id,profile_id,coalesce(artist_id,0),coalesce(recording_id,0),coalesce(release_id,0),coalesce(occurrence_id,0),
		event_id,kind,instance,value,source,observed_at FROM metadata_values
		WHERE source=? AND instance_key(instance)<>instance ORDER BY id`, enrichtypes.MusicBrainzDescriptor.Source)
	if err != nil {
		return false, err
	}
	for queryRows.Next() {
		var row valueRow
		if err := queryRows.Scan(&row.id, &row.profile, &row.artist, &row.recording, &row.release, &row.occurrence,
			&row.eventID, &row.kind, &row.instance, &row.value, &row.source, &row.observedAt); err != nil {
			queryRows.Close()
			return false, err
		}
		rows = append(rows, row)
	}
	if err := queryRows.Err(); err != nil {
		queryRows.Close()
		return false, err
	}
	queryRows.Close()

	changed := false
	for _, row := range rows {
		key := enrichtypes.InstanceKey(row.instance)
		// The unique indexes bind the entity column of the row's kind: recording rows use the
		// occurrence, artist rows the artist and release rows the release.
		var otherID int64
		var otherAt string
		var err error
		switch {
		case row.recording != 0:
			err = tx.QueryRowContext(ctx, `SELECT id,observed_at FROM metadata_values WHERE id<>? AND profile_id=? AND recording_id IS NOT NULL
				AND occurrence_id=? AND kind=? AND instance_key(instance)=? AND value=? AND source=? AND event_id=?
				ORDER BY observed_at,id LIMIT 1`, row.id, row.profile, row.occurrence, row.kind, key, row.value, row.source, row.eventID).Scan(&otherID, &otherAt)
		case row.artist != 0:
			err = tx.QueryRowContext(ctx, `SELECT id,observed_at FROM metadata_values WHERE id<>? AND profile_id=? AND artist_id IS NOT NULL
				AND artist_id=? AND kind=? AND instance_key(instance)=? AND value=? AND source=? AND event_id=?
				ORDER BY observed_at,id LIMIT 1`, row.id, row.profile, row.artist, row.kind, key, row.value, row.source, row.eventID).Scan(&otherID, &otherAt)
		default:
			err = tx.QueryRowContext(ctx, `SELECT id,observed_at FROM metadata_values WHERE id<>? AND profile_id=? AND release_id IS NOT NULL
				AND release_id=? AND kind=? AND instance_key(instance)=? AND value=? AND source=? AND event_id=?
				ORDER BY observed_at,id LIMIT 1`, row.id, row.profile, row.release, row.kind, key, row.value, row.source, row.eventID).Scan(&otherID, &otherAt)
		}
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, `UPDATE metadata_values SET instance=? WHERE id=?`, key, row.id); err != nil {
				return false, err
			}
			changed = true
			continue
		}
		if err != nil {
			return false, err
		}
		// The two rows coincide after the swap: keep the earliest observation in the survivor.
		if rowAt, ok := parseObserved(row.observedAt); ok {
			if other, ok := parseObserved(otherAt); ok && rowAt.Before(other) {
				if _, err := tx.ExecContext(ctx, `UPDATE metadata_values SET observed_at=? WHERE id=?`, row.observedAt, otherID); err != nil {
					return false, err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM metadata_values WHERE id=?`, row.id); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// parseObserved reports whether an observation timestamp uses the stored RFC 3339 format.
func parseObserved(raw string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, raw)
	return at, err == nil
}
