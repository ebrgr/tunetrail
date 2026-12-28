package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
)

// This file carries profile-scoped descriptive metadata through TuneTrail archives (ISSUE-103).

// applyExportMetadata attaches the profile's descriptive values to the occurrence, release and track
// artists of each exported listen. Values from several instances of one source are reported once.
func applyExportMetadata(ctx context.Context, tx *sql.Tx, profile int32, items []*db.ExportItem) error {
	type entity struct {
		column string
		id     int64
	}
	cache := map[entity][]models.DescriptiveObservation{}
	read := func(column string, id int64) ([]models.DescriptiveObservation, error) {
		key := entity{column, id}
		if values, ok := cache[key]; ok || id <= 0 {
			return values, nil
		}
		// column is one of the three constants below, never input.
		//nolint:gosec // column is one of three constants
		rows, err := tx.QueryContext(ctx, `SELECT m.kind,m.value,s.source,min(m.observed_at) FROM descriptive_metadata m
			JOIN metadata_sources s ON s.id=m.source_id WHERE m.profile_id=? AND m.`+column+`=?
			GROUP BY m.kind,m.value,s.source ORDER BY m.kind,m.value,s.source`, profile, id)
		if err != nil {
			return nil, fmt.Errorf("export metadata: %w", err)
		}
		defer rows.Close()
		var values []models.DescriptiveObservation
		for rows.Next() {
			var v models.DescriptiveObservation
			if err := rows.Scan(&v.Kind, &v.Value, &v.Source, &v.ObservedAt); err != nil {
				return nil, fmt.Errorf("export metadata: %w", err)
			}
			values = append(values, v)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("export metadata: %w", err)
		}
		cache[key] = values
		return values, nil
	}
	for _, item := range items {
		var err error
		if item.TrackMetadata, err = read("occurrence_id", int64(item.TrackID)); err != nil {
			return err
		}
		if item.ReleaseMetadata, err = read("release_id", int64(item.ReleaseID)); err != nil {
			return err
		}
		// Listens of one occurrence share the credit slice; they also share these values.
		for i := range item.Artists {
			if item.Artists[i].Metadata, err = read("artist_id", int64(item.Artists[i].ID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// metadataTarget identifies one file entity already written to one local entity in this restore page.
type metadataTarget struct {
	column        string
	local, source int64
	namespace     string
}

// restoreMetadata saves the descriptive values of a restored listen in the destination profile.
func (c archiveCatalog) restoreMetadata(ctx context.Context, occurrence int64, item *db.ExportItem, written map[metadataTarget]bool) error {
	save := func(column string, local, source int64, values []models.DescriptiveObservation) error {
		key := metadataTarget{column, local, source, c.namespace}
		if len(values) == 0 || written[key] {
			return nil
		}
		written[key] = true
		return c.saveMetadata(ctx, column, local, values)
	}
	if err := save("occurrence_id", occurrence, int64(item.TrackID), item.TrackMetadata); err != nil {
		return err
	}
	if len(item.ReleaseMetadata) != 0 {
		var release sql.NullInt64
		if err := c.tx.QueryRowContext(ctx, `SELECT release_id FROM occurrences WHERE id=?`, occurrence).Scan(&release); err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
		if release.Valid {
			if err := save("release_id", release.Int64, int64(item.ReleaseID), item.ReleaseMetadata); err != nil {
				return err
			}
		}
	}
	for _, artist := range item.Artists {
		if artist.ID <= 0 || len(artist.Metadata) == 0 {
			continue
		}
		local, err := c.localArtist(ctx, artist.ID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
		// A reused occurrence may not credit the file artist; the schema would refuse the value.
		var credited bool
		if err := c.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_tracks WHERE track_id=? AND artist_id=?)
			OR EXISTS(SELECT 1 FROM occurrence_credits WHERE occurrence_id=? AND artist_id=?)`,
			occurrence, local, occurrence, local).Scan(&credited); err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
		if credited {
			if err := save("artist_id", local, int64(artist.ID), artist.Metadata); err != nil {
				return err
			}
		}
	}
	return nil
}

// saveMetadata adds the values the profile does not have. A manual field the profile already filled is
// kept as it is, and automatic values are stored under an archive instance of their source, so they are
// never mistaken for answers of a service configured here.
func (c archiveCatalog) saveMetadata(ctx context.Context, column string, entity int64, values []models.DescriptiveObservation) error {
	// column comes from restoreMetadata's constants, never input.
	keep := map[string]bool{}
	for _, v := range values {
		if _, checked := keep[v.Kind]; v.Source != "manual" || checked {
			continue
		}
		var exists bool
		if err := c.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id
			WHERE m.profile_id=? AND m.`+column+`=? AND m.kind=? AND s.source='manual')`, c.profile, entity, v.Kind).Scan(&exists); err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
		keep[v.Kind] = exists
	}
	for _, v := range values {
		instance := "archive:" + c.namespace
		if v.Source == "manual" {
			if keep[v.Kind] {
				continue
			}
			instance = "local" // The instance manual editing reads and replaces.
		}
		if _, err := c.tx.ExecContext(ctx, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES(?,?)`, v.Source, instance); err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
		if _, err := c.tx.ExecContext(ctx, `INSERT OR IGNORE INTO descriptive_metadata(profile_id,`+column+`,source_id,kind,value,observed_at)
			SELECT ?,?,src.id,?,?,? FROM metadata_sources src WHERE src.source=? AND src.instance=?
			AND NOT EXISTS(SELECT 1 FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id
				WHERE m.profile_id=? AND m.`+column+`=? AND m.kind=? AND m.value=? AND s.source=?)`,
			c.profile, entity, v.Kind, v.Value, v.ObservedAt, v.Source, instance,
			c.profile, entity, v.Kind, v.Value, v.Source); err != nil {
			return fmt.Errorf("restore metadata: %w", err)
		}
	}
	return nil
}
