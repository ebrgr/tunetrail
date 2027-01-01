package sqlite

import (
	"context"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
)

// deleteCandidate pairs one candidate listen row with its event identity.
type deleteCandidate struct {
	eventID string
	meta    listenMetaRow
}

// DeleteListensByRecordingMSID removes, in one transaction, every listen of the
// context profile whose derived recording MSID matches at the exact second, plus
// the pending duplicate-review receipts for the same occurrence and second, so a
// later review cannot recreate them (ISSUE-353). The derive function turns each
// candidate's wire metadata into its recording MSID inside the transaction. The
// method returns the number of removed listens; zero means nothing matched. No
// schema change is involved.
func (s *Sqlite) DeleteListensByRecordingMSID(ctx context.Context, msid string, listenedAt int64, derive func(map[string]any) (string, error)) (int, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 || msid == "" {
		return 0, db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Acquire the writer before transactional reads to avoid stale WAL snapshots.
	if _, err := tx.ExecContext(ctx, `DELETE FROM listens WHERE profile_id=? AND 0`, profile); err != nil {
		return 0, err
	}
	// Candidates are only the listens of that profile at that second, found through
	// the profile+time index; the shared projection keeps the computed MSID identical
	// to the one GET user/{user}/listens returned to the client.
	rows, err := tx.QueryContext(ctx, `SELECT l.event_id,l.listened_at,o.id,`+listenMetaColumns+`
		FROM listens l INDEXED BY idx_listens_profile_listened_at
		JOIN occurrences o ON o.id=l.track_id JOIN recordings rec ON rec.id=o.recording_id
		LEFT JOIN releases r ON r.id=o.release_id
		WHERE l.profile_id=? AND l.listened_at=?`, profile, listenedAt)
	if err != nil {
		return 0, err
	}
	// Materialize before the per-row credit queries so the single pooled
	// connection stays available (same pattern as listenBrainzHistory).
	var candidates []deleteCandidate
	for rows.Next() {
		var c deleteCandidate
		if err = rows.Scan(&c.eventID, &c.meta.at, &c.meta.id, &c.meta.title, &c.meta.recording,
			&c.meta.duration, &c.meta.release, &c.meta.releaseID, &c.meta.number, &c.meta.disc, &c.meta.trackID); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, c)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	var events []string
	var tracks []int32
	for _, c := range candidates {
		meta, err := s.listenMetadata(ctx, tx, c.meta)
		if err != nil {
			return 0, err
		}
		derived, err := derive(meta)
		if err != nil {
			return 0, err
		}
		if derived != msid {
			continue
		}
		events = append(events, c.eventID)
		tracks = append(tracks, c.meta.id)
	}
	if len(events) == 0 {
		return 0, nil
	}
	// Delete by event identity so the existing cascades remove receipts, metadata
	// values and relay outbox rows, and the descriptive-metadata triggers prune.
	args := []any{profile}
	for _, id := range events {
		args = append(args, id)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM listens WHERE profile_id=? AND event_id IN (`+inMarks(len(events))+`)`, args...) //nolint:gosec // inMarks returns only question marks
	if err != nil {
		return 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	// Pending duplicate-review receipts carry no event identity yet, so the cascade
	// above cannot reach them; remove the ones for the same occurrence and second in
	// this transaction, otherwise accepting the review would recreate the listen.
	args = []any{profile, listenedAt}
	for _, id := range tracks {
		args = append(args, id)
	}
	//nolint:gosec // inMarks returns only question marks
	if _, err = tx.ExecContext(ctx, `DELETE FROM ingest_events WHERE profile_id=? AND event_id IS NULL
		AND state='pending_duplicate' AND listened_at=? AND occurrence_id IN (`+inMarks(len(tracks))+`)`, args...); err != nil {
		return 0, err
	}
	if err = deleteHistoricalIntegrations(ctx, tx, profile); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return int(deleted), nil
}

// inMarks builds the placeholder list for an IN clause of n values.
func inMarks(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
