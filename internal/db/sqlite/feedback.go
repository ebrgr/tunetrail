package sqlite

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
)

// SetRecordingFeedback stores only the destination profile and preserves newer restore values.
func (s *Sqlite) SetRecordingFeedback(ctx context.Context, f db.RecordingFeedback, restore bool) error {
	validate := f
	if f.Score == 0 {
		validate.Score = 1
	}
	if db.ProfileID(ctx) <= 0 || db.ValidateRecordingFeedback(validate) != nil {
		return db.ErrInvalidInput
	}
	if f.Score == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM recording_feedback WHERE profile_id=? AND recording_mbid=? AND recording_msid=?`, db.ProfileID(ctx), f.RecordingMBID, f.RecordingMSID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO recording_feedback(profile_id,recording_mbid,recording_msid,score,created_at) VALUES(?,?,?,?,?)
 ON CONFLICT(profile_id,recording_mbid,recording_msid) DO UPDATE SET score=excluded.score,created_at=excluded.created_at
 WHERE ?=0 OR excluded.created_at>recording_feedback.created_at`, db.ProfileID(ctx), f.RecordingMBID, f.RecordingMSID, f.Score, f.Created, restore)
	return err
}

// RecordingFeedback returns preferences including those without a surviving listen.
func (s *Sqlite) RecordingFeedback(ctx context.Context) ([]db.RecordingFeedback, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT recording_mbid,recording_msid,score,created_at FROM recording_feedback WHERE profile_id=? ORDER BY created_at DESC,recording_mbid,recording_msid`, db.ProfileID(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []db.RecordingFeedback{}
	for rows.Next() {
		var f db.RecordingFeedback
		if err := rows.Scan(&f.RecordingMBID, &f.RecordingMSID, &f.Score, &f.Created); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FeedbackCatalog projects profile-heard metadata for the application to derive MSIDs.
func (s *Sqlite) FeedbackCatalog(ctx context.Context) ([]db.FeedbackTrack, error) {
	return s.feedbackCatalog(ctx, nil)
}

// FeedbackTracks is FeedbackCatalog limited to some occurrences, so its cost does
// not follow the size of the history. No occurrence reads nothing.
func (s *Sqlite) FeedbackTracks(ctx context.Context, occurrences []int32) ([]db.FeedbackTrack, error) {
	if len(occurrences) == 0 {
		return nil, nil
	}
	return s.feedbackCatalog(ctx, occurrences)
}

// feedbackCatalog shares one projection so both reads derive the same MSIDs.
func (s *Sqlite) feedbackCatalog(ctx context.Context, only []int32) ([]db.FeedbackTrack, error) {
	history, err := s.listenBrainzHistory(ctx, nil, nil, -1, true, only)
	if err != nil {
		return nil, err
	}
	out := make([]db.FeedbackTrack, 0, len(history.Listens))
	for _, item := range history.Listens {
		metadata := item["track_metadata"].(map[string]any)
		mbid, _ := metadata["additional_info"].(map[string]any)["recording_mbid"].(string)
		out = append(out, db.FeedbackTrack{RecordingMBID: mbid, OccurrenceID: item["occurrence_id"].(int32), Metadata: metadata})
	}
	return out, nil
}
