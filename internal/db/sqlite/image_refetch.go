package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
)

var _ db.ImageRefetchStore = (*Sqlite)(nil)

// ImageRecord returns the stored cover and origin of one artist or album (ISSUE-308).
func (s *Sqlite) ImageRecord(ctx context.Context, kind string, id int32) (db.ImageRecord, error) {
	var query string
	switch kind {
	case "artist":
		query = `SELECT image, image_source FROM artists WHERE id = ?`
	case "album":
		query = `SELECT image, image_source FROM releases WHERE id = ?`
	default:
		return db.ImageRecord{}, db.ErrInvalidInput
	}
	var image, source sql.NullString
	err := s.db.QueryRowContext(ctx, query, id).Scan(&image, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ImageRecord{}, db.ErrNotFound
	}
	if err != nil {
		return db.ImageRecord{}, fmt.Errorf("ImageRecord: %w", err)
	}
	return db.ImageRecord{Image: image.String, Source: source.String}, nil
}

// ImageItems reads the same rows as ArtistsWithoutImages and AlbumsWithoutImages, plus the items
// that have a cover. It loads no credits or statistics, because it covers the whole catalog (#18).
func (s *Sqlite) ImageItems(ctx context.Context, kind string) ([]db.ImageItem, error) {
	var query string
	switch kind {
	case "artist":
		query = `SELECT id, name, image, image_source FROM artists_with_name ORDER BY id`
	case "album":
		query = `SELECT id, title, image, image_source FROM releases_with_title ORDER BY id`
	default:
		return nil, db.ErrInvalidInput
	}
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("ImageItems: %w", err)
	}
	defer rows.Close()
	var items []db.ImageItem
	for rows.Next() {
		var item db.ImageItem
		var image, source sql.NullString
		if err := rows.Scan(&item.ID, &item.Name, &image, &source); err != nil {
			return nil, fmt.Errorf("ImageItems: %w", err)
		}
		item.Image, item.Source = image.String, source.String
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ImageItems: %w", err)
	}
	return items, nil
}

// ReplaceFetchedImage is a compare-and-swap on the cover. The origin condition is an allow list:
// uploads and unknown origins never match, and neither does a cover changed during the lookup.
// Avatars live in listening_profiles, which this never writes (ISSUE-308).
func (s *Sqlite) ReplaceFetchedImage(ctx context.Context, kind string, id int32, old string, image uuid.UUID, source string) (bool, error) {
	if id <= 0 || image == uuid.Nil || source == "" {
		return false, db.ErrInvalidInput
	}
	var query string
	switch kind {
	case "artist":
		query = `UPDATE artists SET image = ?, image_source = ? WHERE id = ? AND image IS nullif(?, '')
			AND (image IS NULL OR image_source LIKE 'http://%' OR image_source LIKE 'https://%')`
	case "album":
		query = `UPDATE releases SET image = ?, image_source = ? WHERE id = ? AND image IS nullif(?, '')
			AND (image IS NULL OR image_source LIKE 'http://%' OR image_source LIKE 'https://%')`
	default:
		return false, db.ErrInvalidInput
	}
	result, err := s.db.ExecContext(ctx, query, image.String(), source, id, old)
	if err != nil {
		return false, fmt.Errorf("ReplaceFetchedImage: %w", err)
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}
