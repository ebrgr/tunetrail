package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
)

// archiveImageTables maps a package kind to its catalog table (ISSUE-103).
var archiveImageTables = map[string]string{"artist": "artists", "album": "releases"}

// ArchiveImages returns the cover associations of the given artists or albums.
func (s *Sqlite) ArchiveImages(ctx context.Context, kind string, ids []int32) (map[int32]db.ArchiveImage, error) {
	table := archiveImageTables[kind]
	if table == "" {
		return nil, db.ErrInvalidInput
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("archive images: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,image,coalesce(image_source,'') FROM `+table+`
		WHERE id IN (SELECT value FROM json_each(?)) AND image IS NOT NULL`, string(encoded))
	if err != nil {
		return nil, fmt.Errorf("archive images: %w", err)
	}
	defer rows.Close()
	images := map[int32]db.ArchiveImage{}
	for rows.Next() {
		var id int32
		var raw, source string
		if err := rows.Scan(&id, &raw, &source); err != nil {
			return nil, fmt.Errorf("archive images: %w", err)
		}
		if image, err := uuid.Parse(raw); err == nil && image != uuid.Nil {
			images[id] = db.ArchiveImage{Image: image, Source: source}
		}
	}
	return images, rows.Err()
}

// ArchiveImageTarget resolves an archive artist or album to the item this profile's restore mapped it
// to. localIDs also accepts the identifier itself for an archive of this installation.
func (s *Sqlite) ArchiveImageTarget(ctx context.Context, profile int32, namespace, kind string, source int32, localIDs bool) (db.ArchiveImageTarget, bool, error) {
	var target db.ArchiveImageTarget
	table := archiveImageTables[kind]
	if table == "" || profile <= 0 {
		return target, false, db.ErrInvalidInput
	}
	var image, imageSource sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT t.id,t.image,t.image_source FROM archive_catalog m JOIN `+table+` t ON t.id=m.local_id
		WHERE m.profile_id=? AND m.namespace=? AND m.kind=? AND m.source_id=?`, profile, namespace, table, source).Scan(&target.ID, &image, &imageSource)
	if errors.Is(err, sql.ErrNoRows) && localIDs {
		err = s.db.QueryRowContext(ctx, `SELECT t.id,t.image,t.image_source FROM `+table+` t
			WHERE t.id=? AND EXISTS(SELECT 1 FROM archive_identity WHERE namespace=?)`, source, namespace).Scan(&target.ID, &image, &imageSource)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return target, false, nil
	}
	if err != nil {
		return target, false, fmt.Errorf("archive image target: %w", err)
	}
	if image.Valid {
		id, err := uuid.Parse(image.String)
		if err != nil {
			// An unrecognized local value is still a local image: leave the item alone.
			return target, false, nil
		}
		target.Image = &id
	}
	target.Source = imageSource.String
	return target, true, nil
}

// FillArchiveImage associates a restored cover only while the item still has none. source applies
// when the item records no address: such a file cannot be downloaded again.
func (s *Sqlite) FillArchiveImage(ctx context.Context, kind string, id int32, image uuid.UUID, source string) (bool, error) {
	table := archiveImageTables[kind]
	if table == "" || image == uuid.Nil {
		return false, db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET image=?,image_source=coalesce(image_source,?)
		WHERE id=? AND image IS NULL`, image.String(), source, id)
	if err != nil {
		return false, fmt.Errorf("fill archive image: %w", err)
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
