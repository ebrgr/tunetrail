package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
)

// recordingWriter is the statement surface shared by ingest connections and catalog transactions.
type recordingWriter interface {
	bridgedTrackWriter
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// occurrenceEquivalentSQL matches an occurrence presenting the title ?1 with every credit in the JSON
// array ?2, using the candidate predicate of the release resolver. A credit stored without a link
// still matches by its exact received name, so a standalone presentation of the same track counts.
const occurrenceEquivalentSQL = `(EXISTS (SELECT 1 FROM track_aliases t WHERE t.track_id=o.id AND t.alias=?1
		AND (t.is_primary=1 OR t.source NOT LIKE 'ProfileImport:%'))
	OR (o.legacy_track_id IS NULL AND o.presented_title=?1))
	AND NOT EXISTS (
	  SELECT 1 FROM json_each(?2) c WHERE NOT EXISTS (
	    SELECT 1 FROM artist_tracks t WHERE t.track_id=o.id AND (
			t.artist_id=c.value->>'id' OR (c.value->>'id'=0 AND EXISTS (
				SELECT 1 FROM artist_aliases a WHERE a.artist_id=t.artist_id AND a.alias=c.value->>'name'
				AND (a.is_primary=1 OR a.source NOT LIKE 'ProfileImport:%'))))
	    UNION ALL SELECT 1 FROM occurrence_credits oc WHERE oc.occurrence_id=o.id
			AND (oc.artist_id=c.value->>'id' OR ((c.value->>'id'=0 OR oc.artist_id IS NULL) AND oc.name=c.value->>'name'))))`

// moveOccurrenceRecording reassigns one occurrence without touching its listens (ISSUE-243).
// A transient move row lets trg_identity_occurrence_recording_guard accept the change and makes
// trg_recording_move_revisions relink and revise accepted receipts ('recording_reconciled').
func moveOccurrenceRecording(ctx context.Context, w bridgedTrackWriter, occurrence, from, to int64) error {
	if _, err := w.ExecContext(ctx, `INSERT INTO recording_moves(source_track,destination_track,occurrence_id,original_recording,merged_recording,stage,expires_at)
		VALUES(?,?,?,?,?,0,0)`, occurrence, occurrence, occurrence, from, to); err != nil {
		return err
	}
	result, err := w.ExecContext(ctx, `UPDATE occurrences SET recording_id=? WHERE id=? AND recording_id=?`, to, occurrence, from)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return db.ErrConflict
	}
	// Besides the transient row, drop the occurrence's older merge history: a separated occurrence
	// must never be moved back by an earlier undo, and the other occurrences of those merges stay
	// reversible (ISSUE-349).
	if _, err := w.ExecContext(ctx, `DELETE FROM recording_moves WHERE occurrence_id=?`, occurrence); err != nil {
		return err
	}
	// Receipts still waiting for a decision keep their occurrence and recording consistent.
	if _, err := w.ExecContext(ctx, `UPDATE ingest_events SET recording_id=? WHERE occurrence_id=? AND recording_id=?
		AND state NOT IN ('accepted','duplicate')`, to, occurrence, from); err != nil {
		return err
	}
	// The move may have emptied the source recording; no trigger removes it on UPDATE.
	_, err = w.ExecContext(ctx, `DELETE FROM recordings WHERE id=? AND NOT EXISTS (SELECT 1 FROM occurrences WHERE recording_id=?)`, from, from)
	return err
}

// newDeclaredRecording creates an empty recording without MBID for separated occurrences.
func newDeclaredRecording(ctx context.Context, w bridgedTrackWriter) (int64, error) {
	var id int64
	err := w.QueryRowContext(ctx, `INSERT INTO recordings(musicbrainz_id,mbid_source) VALUES(NULL,'legacy_declared') RETURNING id`).Scan(&id)
	return id, err
}

// clearOccurrenceAbsences forgets every empty answer recorded for the occurrence in all profiles,
// so the sources are asked again (decision-013).
func clearOccurrenceAbsences(ctx context.Context, w bridgedTrackWriter, occurrence int64) error {
	if _, err := w.ExecContext(ctx, `DELETE FROM enrichment_absences WHERE occurrence_id=?`, occurrence); err != nil {
		return err
	}
	_, err := w.ExecContext(ctx, `DELETE FROM identity_absences WHERE occurrence_id=?`, occurrence)
	return err
}

// separateUnprovenSiblings applies rule R1 (ISSUE-243) before a declared recording is promoted by
// release proof: siblings whose own receipts declared the proven MBID but do not present the proven
// title and credits leave together for a new recording without MBID, and their empty answers are
// forgotten. Siblings joined by an administrator's merge, or by history without receipts, declared
// nothing and stay. Equivalent siblings stay, so
// the same track heard with and without an album keeps one recording. Recordings that are already
// validated, or whose MBID differs from the proof, are not promoted here and are left alone.
func separateUnprovenSiblings(ctx context.Context, w recordingWriter, recording, proven int64, proofMBID, title string, credits []byte) error {
	rows, err := w.QueryContext(ctx, `SELECT o.id FROM occurrences o JOIN recordings r ON r.id=o.recording_id
		WHERE o.recording_id=?3 AND o.id<>?4 AND r.mbid_source='legacy_declared'
		  AND (r.musicbrainz_id IS NULL OR r.musicbrainz_id=?5)
		  AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.occurrence_id=o.id
		      AND json_extract(e.original_snapshot,'$.recording_mbid')=?5)
		  AND NOT (`+occurrenceEquivalentSQL+`)
		ORDER BY o.id`, title, string(credits), recording, proven, proofMBID)
	if err != nil {
		return err
	}
	var siblings []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		siblings = append(siblings, id)
	}
	// Close before writing: an ingest connection cannot interleave statements with open rows.
	if err := rows.Close(); err != nil {
		return err
	}
	// Close does not report an interrupted read, and a partial list must not be moved (#86).
	if err := rows.Err(); err != nil {
		return err
	}
	if len(siblings) == 0 {
		return nil
	}
	target, err := newDeclaredRecording(ctx, w)
	if err != nil {
		return err
	}
	for _, id := range siblings {
		if err := moveOccurrenceRecording(ctx, w, id, recording, target); err != nil {
			return err
		}
		if err := clearOccurrenceAbsences(ctx, w, id); err != nil {
			return err
		}
	}
	return nil
}

// requeueOccurrenceLookups marks the occurrence for a fresh consultation in every profile that heard
// it, through the same steps as ReconsultEnrichmentAbsences for one track.
func (s *Sqlite) requeueOccurrenceLookups(ctx context.Context, w recordingWriter, occurrence int64) error {
	rows, err := w.QueryContext(ctx, `SELECT DISTINCT profile_id FROM listens WHERE track_id=? ORDER BY profile_id`, occurrence)
	if err != nil {
		return err
	}
	var profiles []int32
	for rows.Next() {
		var profile int32
		if err := rows.Scan(&profile); err != nil {
			rows.Close()
			return err
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// Close does not report an interrupted read, and a partial list must not be requeued (#86).
	if err := rows.Err(); err != nil {
		return err
	}
	for _, profile := range profiles {
		item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: occurrence}
		if err := s.requeueAbsenceEntity(ctx, w, profile, item); err != nil {
			return err
		}
	}
	return nil
}

// GetOccurrenceRecording reads the recording identity shown by the standalone editor.
func (s *Sqlite) GetOccurrenceRecording(ctx context.Context, occurrence int32) (db.OccurrenceRecording, error) {
	var out db.OccurrenceRecording
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(r.musicbrainz_id,''),r.mbid_source,
		(SELECT count(*) FROM occurrences other WHERE other.recording_id=o.recording_id AND other.id<>o.id),
		o.legacy_track_id IS NULL
		FROM occurrences o JOIN recordings r ON r.id=o.recording_id WHERE o.id=?`, occurrence).
		Scan(&out.MBID, &out.Source, &out.Siblings, &out.Standalone)
	if errors.Is(err, sql.ErrNoRows) {
		return out, db.ErrNotFound
	}
	return out, err
}

// SetOccurrenceRecordingMBID corrects or clears the declared MBID of a standalone occurrence's own
// recording (ISSUE-243). It never goes through tracks, never shares the change with other
// occurrences (a shared recording must be separated first) and never violates the MBID's
// uniqueness: an MBID of another recording is reported so the caller can offer a merge. A change
// forgets the occurrence's empty answers and queues a new lookup (decision-013).
func (s *Sqlite) SetOccurrenceRecordingMBID(ctx context.Context, occurrence int32, mbid uuid.UUID) error {
	if occurrence <= 0 {
		return db.ErrInvalidInput
	}
	return s.withIngestWriter(ctx, func(w *sql.Conn) error {
		var recording int64
		var current sql.NullString
		var standalone bool
		var siblings int64
		err := w.QueryRowContext(ctx, `SELECT o.recording_id,r.musicbrainz_id,o.legacy_track_id IS NULL,
			(SELECT count(*) FROM occurrences other WHERE other.recording_id=o.recording_id AND other.id<>o.id)
			FROM occurrences o JOIN recordings r ON r.id=o.recording_id WHERE o.id=?`, occurrence).
			Scan(&recording, &current, &standalone, &siblings)
		if errors.Is(err, sql.ErrNoRows) {
			return db.ErrNotFound
		}
		if err != nil {
			return err
		}
		// Tracks with an album keep the legacy metadata form, whose triggers own the bridge.
		if !standalone {
			return db.ErrInvalidInput
		}
		if siblings > 0 {
			return db.ErrConflict
		}
		var next any
		if mbid != uuid.Nil {
			next = mbid.String()
			if current.Valid && current.String == mbid.String() {
				return nil
			}
			var owner int32
			err := w.QueryRowContext(ctx, `SELECT min(o.id) FROM recordings r JOIN occurrences o ON o.recording_id=r.id
				WHERE r.musicbrainz_id=? AND r.id<>? GROUP BY r.id`, mbid.String(), recording).Scan(&owner)
			if err == nil {
				return &db.RecordingMBIDTakenError{Occurrence: owner}
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		} else if !current.Valid {
			return nil
		}
		// A person's correction is still a declaration: only release proof validates a recording.
		if _, err := w.ExecContext(ctx, `UPDATE recordings SET musicbrainz_id=?,mbid_source='legacy_declared' WHERE id=?`, next, recording); err != nil {
			return err
		}
		return s.forgetOccurrenceAnswers(ctx, w, int64(occurrence), current.String)
	})
}

// splitOccurrenceIn moves one occurrence of a shared recording into a new recording without MBID;
// listens stay on the occurrence (ISSUE-243).
func splitOccurrenceIn(ctx context.Context, w bridgedTrackWriter, occurrence int64) error {
	var recording, siblings int64
	if err := w.QueryRowContext(ctx, `SELECT recording_id,(SELECT count(*) FROM occurrences x WHERE x.recording_id=o.recording_id AND x.id<>o.id)
		FROM occurrences o WHERE id=?`, occurrence).Scan(&recording, &siblings); err != nil {
		return err
	}
	if siblings == 0 {
		return db.ErrConflict
	}
	target, err := newDeclaredRecording(ctx, w)
	if err != nil {
		return err
	}
	return moveOccurrenceRecording(ctx, w, occurrence, recording, target)
}

// clearOccurrenceMBIDIn leaves the occurrence in a recording without MBID: a shared recording is
// split, an own recording is cleared. A reviewed merge then joins it to the MBID's owner.
func clearOccurrenceMBIDIn(ctx context.Context, w bridgedTrackWriter, occurrence int64) error {
	var recording, siblings int64
	if err := w.QueryRowContext(ctx, `SELECT recording_id,(SELECT count(*) FROM occurrences x WHERE x.recording_id=o.recording_id AND x.id<>o.id)
		FROM occurrences o WHERE id=?`, occurrence).Scan(&recording, &siblings); err != nil {
		return err
	}
	if siblings > 0 {
		return splitOccurrenceIn(ctx, w, occurrence)
	}
	_, err := w.ExecContext(ctx, `UPDATE recordings SET musicbrainz_id=NULL,mbid_source='legacy_declared' WHERE id=?`, recording)
	return err
}

// forgetOccurrenceAnswers frees a new lookup of a changed occurrence in every profile (decision-013).
// Declarations of the replaced MBID stored by earlier lookups are dropped, so they cannot become
// the next lookup key of a recording left without MBID.
func (s *Sqlite) forgetOccurrenceAnswers(ctx context.Context, w recordingWriter, occurrence int64, replaced string) error {
	if replaced != "" {
		if _, err := w.ExecContext(ctx, `DELETE FROM metadata_values WHERE occurrence_id=? AND kind='mbid' AND value=?`, occurrence, replaced); err != nil {
			return err
		}
	}
	if err := clearOccurrenceAbsences(ctx, w, occurrence); err != nil {
		return err
	}
	return s.requeueOccurrenceLookups(ctx, w, occurrence)
}
