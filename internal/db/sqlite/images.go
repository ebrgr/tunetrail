package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

func (s *Sqlite) ImageHasAssociation(ctx context.Context, image uuid.UUID) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM artists WHERE image = ?
			UNION ALL
			SELECT 1 FROM releases WHERE image = ?
 UNION ALL SELECT 1 FROM listening_profiles WHERE avatar_image_id = ?
		)`, image.String(), image.String(), image.String()).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("ImageHasAssociation: %w", err)
	}
	return exists == 1, nil
}

func (s *Sqlite) GetImageSource(ctx context.Context, image uuid.UUID) (string, error) {
	var src sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT image_source FROM artists WHERE image = ?
		UNION ALL
		SELECT image_source FROM releases WHERE image = ?
		LIMIT 1`,
		image.String(), image.String()).Scan(&src)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("GetImageSource: %w", err)
	}
	return src.String, nil
}

// GetUserUploadedImageIDs returns the complete list or an error, because the image cache migration
// deletes every file that is not listed (#86).
func (s *Sqlite) GetUserUploadedImageIDs(ctx context.Context) ([]uuid.UUID, error) {
	ret := make([]uuid.UUID, 0)
	for _, query := range []string{
		`SELECT image FROM artists WHERE image_source = 'User Upload' AND image IS NOT NULL`,
		`SELECT image FROM releases WHERE image_source = 'User Upload' AND image IS NOT NULL`,
	} {
		ids, err := s.readImageIDs(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("GetUserUploadedImageIDs: %w", err)
		}
		ret = append(ret, ids...)
	}
	return ret, nil
}

// readImageIDs reads one column of image IDs and closes its rows on every path (#86).
func (s *Sqlite) readImageIDs(ctx context.Context, query string) ([]uuid.UUID, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("rows.Scan: %w", err)
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("uuid.Parse: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows.Err: %w", err)
	}
	return ids, nil
}

// ListeningImageExists probes image-linked occurrences directly before checking the allowed profile.
func (s *Sqlite) ListeningImageExists(ctx context.Context, image uuid.UUID, profileID, playingTrackID int32) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		WITH matching_tracks(id) AS (
			SELECT t.id FROM releases r JOIN tracks t ON t.release_id=r.id WHERE r.image=?
			UNION ALL
			SELECT at.track_id FROM artists a JOIN artist_tracks at ON at.artist_id=a.id WHERE a.image=?
            UNION ALL
            SELECT c.occurrence_id FROM artists a JOIN occurrence_credits c ON c.artist_id=a.id WHERE a.image=?
			UNION ALL
			SELECT t.id FROM artists a JOIN artist_releases ar ON ar.artist_id=a.id
			JOIN tracks t ON t.release_id=ar.release_id WHERE a.image=?
		)
		SELECT EXISTS (
			SELECT 1 FROM matching_tracks t
			WHERE t.id=? OR EXISTS (
				SELECT 1 FROM listens l JOIN listening_profiles p ON p.id=l.profile_id
				WHERE l.track_id=t.id AND (p.id=? OR (?=0 AND p.require_login=0))
			)
		)`, image.String(), image.String(), image.String(), image.String(), playingTrackID, profileID, profileID).Scan(&exists)
	return exists, err
}

// DirectoryAvatarExists authorizes the deliberately public avatar exception.
func (s *Sqlite) DirectoryAvatarExists(ctx context.Context, image uuid.UUID) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM listening_profiles WHERE avatar_image_id=?)`, image.String()).Scan(&exists)
	return exists, err
}
